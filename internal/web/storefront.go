package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/platform/logging"
	mediapkg "github.com/dukerupert/hiri/internal/platform/media"
	"github.com/dukerupert/hiri/internal/platform/newsletter"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/ui/storefront"
)

// retailVisibility restricts a storefront product query to the public tier. The retail
// storefront never shows wholesale or restricted products; the rule is owned by
// CatalogService.AccessibleFilter (retail = the zero-value viewer), not rebuilt here.
func (d *Deps) retailVisibility() *store.VisibilityContext {
	vc := d.CatalogService.AccessibleFilter(domain.ProductViewer{})
	return &vc
}

// handleStorefrontHome renders the landing page with featured products.
func (d *Deps) handleStorefrontHome(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Fetch up to 5 active products: one becomes the hero banner (is_featured,
	// falling back to the most recent), the remaining four fill the grid below.
	activeStatus := domain.ProductStatusActive
	isFeatured := true
	filter := store.ProductFilter{
		Limit:      5,
		Offset:     0,
		Status:     &activeStatus,
		Visibility: d.retailVisibility(),
	}
	featuredFilter := store.ProductFilter{
		Limit:      1,
		Status:     &activeStatus,
		IsFeatured: &isFeatured,
		Visibility: d.retailVisibility(),
	}

	var products []domain.Product
	var cards []storefront.ProductCard
	var heroIdx int
	var featuredHeroURL string
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		products, txErr = d.CatalogService.ListProducts(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}

		// The featured product may not be in the top 5 newest — fetch it
		// directly so the toggle always wins over recency.
		featured, txErr := d.CatalogService.ListProducts(ctx, tx, featuredFilter)
		if txErr != nil {
			return txErr
		}

		// Pick the hero: prefer the explicitly featured product, else fall back
		// to the first one returned (newest by created_at).
		heroIdx = -1
		if len(featured) > 0 {
			for i, p := range products {
				if p.ID == featured[0].ID {
					heroIdx = i
					break
				}
			}
			if heroIdx == -1 {
				// Prepend the featured product and trim to keep the grid at 5.
				products = append([]domain.Product{featured[0]}, products...)
				if len(products) > filter.Limit {
					products = products[:filter.Limit]
				}
				heroIdx = 0
			}
		}
		if heroIdx == -1 && len(products) > 0 {
			heroIdx = 0
		}

		cards = make([]storefront.ProductCard, len(products))
		for i, p := range products {
			cards[i] = storefront.ProductCard{
				Product:      p,
				CurrencyCode: "USD",
			}

			media, mediaErr := d.CatalogService.ListProductMedia(ctx, tx, p.ID)
			if mediaErr != nil {
				return mediaErr
			}
			if len(media) > 0 {
				cards[i].ThumbnailURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantCard)
				if i == heroIdx {
					featuredHeroURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantHero)
				}
			}

			variants, varErr := d.CatalogService.ListActiveVariantsForChannel(ctx, tx, p.ID, domain.ChannelRetail)
			if varErr != nil {
				return varErr
			}
			for _, v := range variants {
				if v.IsDefault {
					price, priceErr := d.PricingService.GetBasePrice(ctx, tx, v.ID, "USD")
					if priceErr == nil {
						cards[i].BasePrice = &price.Amount
					}
					labels, labelErr := d.CatalogService.VariantOptionLabels(ctx, tx, v.ID)
					if labelErr != nil {
						return labelErr
					}
					cards[i].SizeLabel = bagSizeLabel(labels)
					break
				}
			}

			attrVals, attrErr := d.AttributeService.ListProductAttributeValues(ctx, tx, p.ID)
			if attrErr != nil {
				return attrErr
			}
			cards[i].Coffee = buildCoffeeAttrs(attrVals)
		}
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	props := storefront.HomePageProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	if heroIdx >= 0 && heroIdx < len(cards) {
		props.FeaturedProduct = &cards[heroIdx]
		props.HeroImageURL = featuredHeroURL
		grid := make([]storefront.ProductCard, 0, len(cards)-1)
		grid = append(grid, cards[:heroIdx]...)
		grid = append(grid, cards[heroIdx+1:]...)
		props.FeaturedProducts = grid
	}

	if IsHTMX(r) {
		storefront.HomeContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.HomePage(props).Render(ctx, w) //nolint:errcheck
}

const catalogPageSize = 12

// handleStorefrontCatalog renders the product catalog page.
func (d *Deps) handleStorefrontCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	categorySlug := r.URL.Query().Get("category")
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	filter := store.ProductFilter{
		Limit:      catalogPageSize,
		Offset:     (page - 1) * catalogPageSize,
		Search:     search,
		Visibility: d.retailVisibility(),
	}
	// Only show active products on the storefront.
	activeStatus := domain.ProductStatusActive
	filter.Status = &activeStatus

	// Load filterable attribute keys for filter UI and param validation.
	var filterableKeys []domain.AttributeKey
	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		filterableKeys, txErr = d.AttributeService.ListFilterableKeys(ctx, tx)
		return txErr
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	// Parse attribute filter params from URL.
	activeFilters := make(map[string][]string)
	filterableBySlug := make(map[string]domain.AttributeKey, len(filterableKeys))
	for _, key := range filterableKeys {
		filterableBySlug[key.Slug] = key
	}
	for slug, key := range filterableBySlug {
		// Read from the public URL param name (e.g. `origin` maps to the
		// `regions` slug). Fall back to the slug itself so legacy links and
		// external backlinks (where the slug matched the param) keep working.
		raw := r.URL.Query().Get(storefront.FilterSlugToParam(slug))
		if raw == "" && storefront.FilterSlugToParam(slug) != slug {
			raw = r.URL.Query().Get(slug)
		}
		if raw == "" {
			continue
		}
		values := strings.Split(raw, ",")
		// Validate values against allowed list (for enum types).
		var valid []string
		for _, v := range values {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if key.IsEnumType() && len(key.AllowedValues) > 0 {
				for _, allowed := range key.AllowedValues {
					if v == allowed {
						valid = append(valid, v)
						break
					}
				}
			} else {
				// boolean or text types — accept as-is
				valid = append(valid, v)
			}
		}
		if len(valid) == 0 {
			continue
		}
		activeFilters[slug] = valid
		af := store.AttributeFilter{KeySlug: slug}
		if key.IsMultiType() {
			af.Values = valid
		} else {
			af.Value = valid[0]
		}
		filter.Attributes = append(filter.Attributes, af)
	}

	// If filtering by category, resolve the taxon.
	if categorySlug != "" {
		var taxon *domain.Taxon
		err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			var txErr error
			taxon, txErr = d.CatalogService.GetTaxonBySlug(ctx, tx, categorySlug)
			return txErr
		})
		if err != nil {
			if errors.Is(err, app.ErrTaxonNotFound) {
				// Unknown category — show all products.
			} else {
				Error(w, r, err)
				return
			}
		}
		if taxon != nil {
			filter.TaxonID = &taxon.ID
		}
	}

	var products []domain.Product
	var taxons []domain.Taxon
	var totalCount int

	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		products, txErr = d.CatalogService.ListProducts(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}
		totalCount, txErr = d.CatalogService.CountProducts(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}
		taxons, txErr = d.CatalogService.ListRootTaxons(ctx, tx)
		if txErr != nil {
			return txErr
		}
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	totalPages := (totalCount + catalogPageSize - 1) / catalogPageSize
	if totalPages < 1 {
		totalPages = 1
	}

	// Build product cards with thumbnails, prices, and coffee attributes.
	cards := make([]storefront.ProductCard, len(products))
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		for i, p := range products {
			cards[i] = storefront.ProductCard{
				Product:      p,
				CurrencyCode: "USD",
			}

			// Get thumbnail (first media item).
			media, mediaErr := d.CatalogService.ListProductMedia(ctx, tx, p.ID)
			if mediaErr != nil {
				return mediaErr
			}
			if len(media) > 0 {
				cards[i].ThumbnailURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantCard)
			}

			// Get price from default variant.
			variants, varErr := d.CatalogService.ListActiveVariantsForChannel(ctx, tx, p.ID, domain.ChannelRetail)
			if varErr != nil {
				return varErr
			}
			for _, v := range variants {
				if v.IsDefault {
					price, priceErr := d.PricingService.GetBasePrice(ctx, tx, v.ID, "USD")
					if priceErr != nil {
						if errors.Is(priceErr, app.ErrPriceNotFound) {
							break
						}
						return priceErr
					}
					cards[i].BasePrice = &price.Amount
					labels, labelErr := d.CatalogService.VariantOptionLabels(ctx, tx, v.ID)
					if labelErr != nil {
						return labelErr
					}
					cards[i].SizeLabel = bagSizeLabel(labels)
					break
				}
			}

			// Get coffee attributes.
			attrVals, attrErr := d.AttributeService.ListProductAttributeValues(ctx, tx, p.ID)
			if attrErr != nil {
				return attrErr
			}
			cards[i].Coffee = buildCoffeeAttrs(attrVals)
		}
		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	// Build catalog filter list for the sidebar UI (top 3 only).
	catalogFilterSlugs := []string{"roast-level", "regions", "is-decaf"}
	catalogFilters := make([]storefront.CatalogFilter, 0, len(catalogFilterSlugs))
	for _, slug := range catalogFilterSlugs {
		if key, ok := filterableBySlug[slug]; ok {
			catalogFilters = append(catalogFilters, storefront.CatalogFilter{
				Key:          key,
				ActiveValues: activeFilters[key.Slug],
			})
		}
	}

	props := storefront.CatalogPageProps{
		Products:      cards,
		Taxons:        taxons,
		ActiveTaxon:   categorySlug,
		Search:        search,
		Filters:       catalogFilters,
		ActiveFilters: activeFilters,
		Page:          page,
		TotalPages:    totalPages,
		CartCount:     d.cartItemCountFromCookie(r),
		CanonicalURL:  d.BaseURL + r.URL.Path,
		BaseURL:       d.BaseURL,
	}

	if IsHTMX(r) {
		if r.Header.Get("HX-Target") == "catalog-results" {
			// Filter click: swap just the sidebar + grid area.
			storefront.CatalogResults(props).Render(ctx, w) //nolint:errcheck
			return
		}
		storefront.CatalogContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.CatalogPage(props).Render(ctx, w) //nolint:errcheck
}

// loadSubscribableCards loads active subscribable retail products as
// subscription cards (thumbnail, default-variant price, coffee attributes)
// along with the active plans. Shared by the subscriptions landing page and
// the coffee quiz.
func (d *Deps) loadSubscribableCards(ctx context.Context) ([]storefront.SubscriptionProductCard, []domain.SubscriptionPlan, error) {
	subscribable := true
	activeStatus := domain.ProductStatusActive
	filter := store.ProductFilter{
		Status:       &activeStatus,
		Subscribable: &subscribable,
		Limit:        50,
		Visibility:   d.retailVisibility(),
	}

	var products []domain.Product
	var plans []domain.SubscriptionPlan

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		products, txErr = d.CatalogService.ListProducts(ctx, tx, filter)
		if txErr != nil {
			return txErr
		}
		plans, txErr = d.SubscriptionService.ListActivePlans(ctx, tx)
		return txErr
	})
	if err != nil {
		return nil, nil, err
	}

	// Compute max discount across plans
	maxDiscount := 0
	for _, p := range plans {
		if p.DiscountPct > maxDiscount {
			maxDiscount = p.DiscountPct
		}
	}

	cards := make([]storefront.SubscriptionProductCard, len(products))
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		for i, p := range products {
			cards[i] = storefront.SubscriptionProductCard{
				Product:     p,
				MaxDiscount: maxDiscount,
			}

			media, mediaErr := d.CatalogService.ListProductMedia(ctx, tx, p.ID)
			if mediaErr != nil {
				return mediaErr
			}
			if len(media) > 0 {
				cards[i].ThumbnailURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantCard)
			}

			variants, varErr := d.CatalogService.ListActiveVariantsForChannel(ctx, tx, p.ID, domain.ChannelRetail)
			if varErr != nil {
				return varErr
			}
			for _, v := range variants {
				if v.IsDefault {
					price, priceErr := d.PricingService.GetBasePrice(ctx, tx, v.ID, "USD")
					if priceErr != nil {
						if errors.Is(priceErr, app.ErrPriceNotFound) {
							break
						}
						return priceErr
					}
					cards[i].BasePrice = &price.Amount
					break
				}
			}

			attrVals, attrErr := d.AttributeService.ListProductAttributeValues(ctx, tx, p.ID)
			if attrErr != nil {
				return attrErr
			}
			cards[i].Coffee = buildCoffeeAttrs(attrVals)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return cards, plans, nil
}

// handleSubscriptionsPage renders the subscriptions landing page.
func (d *Deps) handleSubscriptionsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	cards, plans, err := d.loadSubscribableCards(ctx)
	if err != nil {
		Error(w, r, err)
		return
	}

	discountPct := 0
	for _, p := range plans {
		discountPct = max(discountPct, p.DiscountPct)
	}
	var costs storefront.GrindCosts
	var offer *storefront.GrindOffer
	// Best-effort: the page renders without the cost figures or the offer
	// line rather than failing.
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		costs = d.grindCosts(ctx, tx, cards, discountPct)
		offer = d.grindOffer(ctx, tx, r, discountedPrice(costs.BagCents, discountPct))
		return nil
	}); err != nil {
		logging.FromContext(ctx).WarnContext(ctx, "daily grind: costs and offer", "error", err)
	}

	props := storefront.SubscriptionsPageProps{
		Products:     cards,
		Plans:        plans,
		Offer:        offer,
		Costs:        costs,
		VideoBaseURL: d.DailyGrindVideoBaseURL,
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}

	// The response differs with HX-Request (content alone vs the whole page).
	w.Header().Add("Vary", "HX-Request")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if IsHTMX(r) {
		storefront.SubscriptionsContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.SubscriptionsPage(props).Render(ctx, w) //nolint:errcheck
}

// handlePrivacyPage renders the privacy policy page.
func (d *Deps) handlePrivacyPage(w http.ResponseWriter, r *http.Request) {
	props := storefront.PrivacyProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	if IsHTMX(r) {
		storefront.PrivacyContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.PrivacyPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleNewsletterThanksPage renders the post-signup landing page after a
// newsletter signup without htmx redirects back here.
func (d *Deps) handleNewsletterThanksPage(w http.ResponseWriter, r *http.Request) {
	props := storefront.NewsletterThanksProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	if IsHTMX(r) {
		storefront.NewsletterThanksContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.NewsletterThanksPage(props).Render(r.Context(), w) //nolint:errcheck
}

// newsletterStatus renders the inline result fragment the footer form swaps
// into #newsletter-status. Kept here rather than in ui/ because it is two
// spans of text with no layout of its own.
func newsletterStatus(w http.ResponseWriter, msg string, ok bool) {
	cls := "font-oswald text-sm text-candle"
	if !ok {
		cls = "font-oswald text-sm text-paper-warm"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<p class=%q>%s</p>`, cls, html.EscapeString(msg))
}

// handleNewsletterSubscribe proxies a footer signup to listmonk.
//
// The form posts here, not to listmonk, so the honeypot and the per-IP rate
// limiter below run before an address reaches the list. (It once posted
// straight to the old list service with the API key in a hidden input, which
// bots scraped and replayed.)
func (d *Deps) handleNewsletterSubscribe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if err := r.ParseForm(); err != nil {
		Error(w, r, err)
		return
	}

	// Success response, shared by the real path and the honeypot path so a bot
	// cannot tell a hit from a miss.
	accept := func() {
		if IsHTMX(r) {
			newsletterStatus(w, "You're on the list. Watch your inbox.", true)
			return
		}
		http.Redirect(w, r, "/newsletter/thanks", http.StatusSeeOther)
	}

	// Honeypot — hidden field no real user can see, let alone fill.
	if strings.TrimSpace(r.FormValue("website")) != "" {
		d.Logger.Info("newsletter honeypot triggered", "ip", ratelimit.ClientIP(r))
		accept()
		return
	}

	addr := domain.NormalizeEmail(r.FormValue("email"))
	if addr == "" || len(addr) > 254 {
		if IsHTMX(r) {
			newsletterStatus(w, "That email doesn't look right. Try again?", false)
			return
		}
		http.Error(w, "Invalid email address", http.StatusBadRequest)
		return
	}
	if _, err := mail.ParseAddress(addr); err != nil {
		if IsHTMX(r) {
			newsletterStatus(w, "That email doesn't look right. Try again?", false)
			return
		}
		http.Error(w, "Invalid email address", http.StatusBadRequest)
		return
	}

	// No Turnstile here yet, deliberately: the footer form is on every
	// storefront page, so a widget would pull Cloudflare's script site-wide.
	// Honeypot + per-IP limit + a server-held key is the first line. If spam
	// persists, adding the widget means threading TurnstileSiteKey through the
	// storefront layout props and verifying the token above this call.
	if err := d.Newsletter.Subscribe(ctx, addr, ""); err != nil {
		if errors.Is(err, newsletter.ErrRejected) {
			d.Logger.Info("newsletter subscribe rejected", "error", err)
			if IsHTMX(r) {
				newsletterStatus(w, "We couldn't add that address. Try another?", false)
				return
			}
			http.Error(w, "Could not subscribe that address", http.StatusBadRequest)
			return
		}
		d.Logger.Error("newsletter subscribe failed", "error", err)
		if IsHTMX(r) {
			newsletterStatus(w, "Something went sideways. Try again in a bit.", false)
			return
		}
		http.Error(w, "Subscription temporarily unavailable", http.StatusServiceUnavailable)
		return
	}

	accept()
}

// handleTermsPage renders the terms of service page.
func (d *Deps) handleTermsPage(w http.ResponseWriter, r *http.Request) {
	props := storefront.TermsProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	if IsHTMX(r) {
		storefront.TermsContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.TermsPage(props).Render(r.Context(), w) //nolint:errcheck
}

// aboutProps is what every render of the About page needs. Local delivery
// is read from the same settings checkout offers it by; a failed load just
// leaves the "deliver locally" clause out.
func (d *Deps) aboutProps(r *http.Request) storefront.AboutProps {
	props := storefront.AboutProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + "/about",
	}
	err := store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		cfg, err := d.CheckoutService.GetShippingConfig(r.Context(), tx)
		if err != nil {
			return err
		}
		// Mirror EligibleLocalMethods: delivery is only offered to a local zip.
		props.LocalDelivery = len(cfg.LocalZipCodes) > 0 && cfg.LocalDeliveryEnabled
		return nil
	})
	if err != nil {
		logging.FromContext(r.Context()).ErrorContext(r.Context(), "about page: load shipping config", "error", err)
	}
	return props
}

// renderAbout writes the About page, or just its content for htmx.
func renderAbout(w http.ResponseWriter, r *http.Request, props storefront.AboutProps) {
	// The content starts with <section>, which Go's sniffing calls text/plain.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if IsHTMX(r) {
		storefront.AboutContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.AboutPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleAboutPage renders the about page with optional contact form success.
func (d *Deps) handleAboutPage(w http.ResponseWriter, r *http.Request) {
	props := d.aboutProps(r)
	props.ContactSuccess = r.URL.Query().Get("sent") == "1"
	renderAbout(w, r, props)
}

// handleContactSubmit processes the contact form submission and sends the email via Postmark.
func (d *Deps) handleContactSubmit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if err := r.ParseForm(); err != nil {
		Error(w, r, err)
		return
	}

	// Honeypot — if the hidden "website" field is filled, silently accept (bot).
	if r.PostFormValue("website") != "" {
		http.Redirect(w, r, "/about?sent=1#contact", http.StatusSeeOther)
		return
	}

	name := strings.TrimSpace(r.PostFormValue("name"))
	fromEmail := strings.TrimSpace(r.PostFormValue("email"))
	subject := strings.TrimSpace(r.PostFormValue("subject"))
	message := strings.TrimSpace(r.PostFormValue("message"))

	// Basic validation
	if name == "" || fromEmail == "" || subject == "" || message == "" {
		props := d.aboutProps(r)
		props.ContactError = "Please fill in all fields."
		renderAbout(w, r, props)
		return
	}

	// Send email to staff
	htmlBody := fmt.Sprintf(
		"<h2>Contact Form Submission</h2>"+
			"<p><strong>Name:</strong> %s</p>"+
			"<p><strong>Email:</strong> %s</p>"+
			"<p><strong>Subject:</strong> %s</p>"+
			"<hr/>"+
			"<p>%s</p>",
		html.EscapeString(name),
		html.EscapeString(fromEmail),
		html.EscapeString(subject),
		strings.ReplaceAll(html.EscapeString(message), "\n", "<br/>"),
	)
	textBody := fmt.Sprintf(
		"Contact Form Submission\n\nName: %s\nEmail: %s\nSubject: %s\n\n%s",
		name, fromEmail, subject, message,
	)

	_, err := d.Mailer.Send(ctx, email.Message{
		From:    d.EmailFrom,
		To:      d.StaffEmail,
		Subject: "Contact: " + subject,
		HTML:    htmlBody,
		Text:    textBody,
		Tag:     "contact-form",
	})
	if err != nil {
		logging.FromContext(ctx).ErrorContext(ctx, "contact form email failed", "error", err)
		props := d.aboutProps(r)
		props.ContactError = "Something went wrong sending your message. Please try again."
		renderAbout(w, r, props)
		return
	}

	// Redirect to avoid form resubmission on refresh
	http.Redirect(w, r, "/about?sent=1#contact", http.StatusSeeOther)
}

// handleWholesaleLandingPage renders the wholesale & white label info page.
func (d *Deps) handleWholesaleLandingPage(w http.ResponseWriter, r *http.Request) {
	props := storefront.WholesaleProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	if IsHTMX(r) {
		storefront.WholesaleContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.WholesalePage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleShippingPage renders the shipping & returns policy page.
func (d *Deps) handleShippingPage(w http.ResponseWriter, r *http.Request) {
	props := storefront.ShippingProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	// The rates paragraph quotes the settings checkout charges by. A failed
	// load still renders the policy page, just without figures.
	err := store.Tx(r.Context(), d.Pool, func(tx pgx.Tx) error {
		cfg, err := d.CheckoutService.GetShippingConfig(r.Context(), tx)
		if err != nil {
			return err
		}
		props.RatesKnown = true
		props.FlatRateCents = cfg.FlatRateCents
		props.FreeShippingThresholdCents = cfg.FreeShippingThreshold
		// Mirror EligibleLocalMethods: a channel is only offered to a local zip.
		hasLocalZips := len(cfg.LocalZipCodes) > 0
		props.LocalDelivery = hasLocalZips && cfg.LocalDeliveryEnabled
		props.LocalPickup = hasLocalZips && cfg.LocalPickupEnabled
		return nil
	})
	if err != nil {
		logging.FromContext(r.Context()).Error("shipping page: load shipping config", "error", err)
	}
	if IsHTMX(r) {
		storefront.ShippingContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.ShippingPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleNotFoundPage renders the branded 404 page.
func (d *Deps) handleNotFoundPage(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	props := storefront.NotFoundProps{
		CartCount:    d.cartItemCountFromCookie(r),
		CanonicalURL: d.BaseURL + r.URL.Path,
	}
	if IsHTMX(r) {
		storefront.NotFoundContent(props).Render(r.Context(), w) //nolint:errcheck
		return
	}
	storefront.NotFoundPage(props).Render(r.Context(), w) //nolint:errcheck
}

// handleStorefrontProduct renders a single product detail page.
func (d *Deps) handleStorefrontProduct(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slug := r.PathValue("slug")

	var product *domain.Product
	var media []domain.ProductMedia
	var variants []domain.Variant
	var options []storefront.OptionWithValues
	var variantsWithPrices []storefront.VariantWithPrice
	var variantMap map[string]storefront.VariantOptionEntry
	var defaultPrice *int
	var defaultSKU string
	var plans []domain.SubscriptionPlan
	var coffeeAttrs *storefront.CoffeeAttrs
	var dealersChoice bool
	var dealersChoiceSizes []int
	var dealersChoiceDecafChoice bool
	var prevNav, nextNav *storefront.ProductNav
	var roastBased bool

	err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error

		// Get product by slug.
		product, txErr = d.CatalogService.GetProductBySlug(ctx, tx, slug)
		if txErr != nil {
			return txErr
		}

		// The retail storefront only serves public products. Non-public
		// (wholesale/restricted) products 404 here so we never confirm the slug exists.
		if product.Visibility != domain.ProductVisibilityPublic {
			return app.ErrProductNotFound
		}

		// Get media.
		media, txErr = d.CatalogService.ListProductMedia(ctx, tx, product.ID)
		if txErr != nil {
			return txErr
		}

		// Get coffee attributes early so we can use the roast level to pick
		// neighbors on a "lighter / darker" axis below.
		attrVals, attrErr := d.AttributeService.ListProductAttributeValues(ctx, tx, product.ID)
		if attrErr != nil {
			return attrErr
		}
		coffeeAttrs = buildCoffeeAttrs(attrVals)

		pickRules, prErr := d.DealersChoiceService.ListOfferedRules(ctx, tx, product.ID)
		if prErr != nil {
			return prErr
		}
		dealersChoice = len(pickRules) > 0
		dealersChoiceSizes, dealersChoiceDecafChoice = dealersChoiceOffer(pickRules)

		// "Lighter or darker?" follows the spec's fixed scale for the coffees
		// it names, one card at either end; Rev It Up is off the scale and
		// gets no pair. Coffees the scale doesn't name fall back to roast
		// level, then to catalog neighbours.
		lighterSlug, darkerSlug, onScale := storefront.LighterDarkerSlugs(product.Slug)
		offScale := storefront.OffTheScale(product.Slug)
		if onScale {
			prevNav = scaleNeighbor(ctx, tx, d, lighterSlug)
			nextNav = scaleNeighbor(ctx, tx, d, darkerSlug)
			roastBased = true
		}
		if !onScale && !offScale && coffeeAttrs != nil && validRoast(coffeeAttrs.RoastLevel) {
			lighter, darker := findRoastNeighbors(ctx, tx, d, product.ID, coffeeAttrs.RoastLevel)
			if lighter != nil || darker != nil {
				prevNav = lighter
				nextNav = darker
				roastBased = true
			}
		}

		if !onScale && !offScale && (prevNav == nil || nextNav == nil) {
			activeStatus := domain.ProductStatusActive
			siblings, sibErr := d.CatalogService.ListProducts(ctx, tx, store.ProductFilter{
				Status:     &activeStatus,
				Limit:      500,
				Visibility: d.retailVisibility(),
			})
			if sibErr != nil {
				return sibErr
			}
			if len(siblings) > 1 {
				idx := -1
				for i, p := range siblings {
					if p.ID == product.ID {
						idx = i
						break
					}
				}
				if idx >= 0 {
					if prevNav == nil {
						prev := siblings[(idx-1+len(siblings))%len(siblings)]
						prevNav = buildProductNav(ctx, tx, d, prev)
					}
					if nextNav == nil {
						next := siblings[(idx+1)%len(siblings)]
						nextNav = buildProductNav(ctx, tx, d, next)
					}
					// If the fallback would point back at the current product
					// (single-sibling edge case), drop the section entirely.
					if prevNav != nil && nextNav != nil && prevNav.Slug == nextNav.Slug {
						roastBased = false
					}
				}
			}
		}

		// Get variants with prices (retail channel — wholesale-only sizes hidden).
		variants, txErr = d.CatalogService.ListActiveVariantsForChannel(ctx, tx, product.ID, domain.ChannelRetail)
		if txErr != nil {
			return txErr
		}

		variantsWithPrices = make([]storefront.VariantWithPrice, len(variants))
		for i, v := range variants {
			vwp := storefront.VariantWithPrice{
				Variant:      v,
				CurrencyCode: "USD",
			}
			price, priceErr := d.PricingService.GetBasePrice(ctx, tx, v.ID, "USD")
			if priceErr != nil {
				if !errors.Is(priceErr, app.ErrPriceNotFound) {
					return priceErr
				}
			} else {
				vwp.BasePrice = &price.Amount
				if v.IsDefault {
					defaultPrice = &price.Amount
					defaultSKU = v.SKU
				}
			}
			variantsWithPrices[i] = vwp
		}

		// Build variant → option value mapping for JS variant resolution.
		variantMap = make(map[string]storefront.VariantOptionEntry, len(variantsWithPrices))
		for _, vwp := range variantsWithPrices {
			vovs, vovErr := d.CatalogService.ListVariantOptionValues(ctx, tx, vwp.Variant.ID)
			if vovErr != nil {
				return vovErr
			}
			ids := make([]string, len(vovs))
			for j, vov := range vovs {
				ids[j] = vov.ProductOptionValueID.String()
			}
			variantMap[vwp.Variant.ID.String()] = storefront.VariantOptionEntry{
				OptionValueIDs: ids,
				Price:          vwp.BasePrice,
			}
		}

		// Only load subscription plans for subscribable products.
		if product.Subscribable {
			plans, txErr = d.SubscriptionService.ListActivePlans(ctx, tx)
			if txErr != nil {
				return txErr
			}
			domain.SortPlansByInterval(plans)
		}

		// Get options with values.
		opts, optErr := d.CatalogService.ListProductOptions(ctx, tx, product.ID)
		if optErr != nil {
			return optErr
		}

		options = make([]storefront.OptionWithValues, len(opts))
		for i, opt := range opts {
			values, valErr := d.CatalogService.ListProductOptionValues(ctx, tx, opt.ID)
			if valErr != nil {
				return valErr
			}
			options[i] = storefront.OptionWithValues{
				Option: opt,
				Values: values,
			}
		}

		return nil
	})
	if err != nil {
		Error(w, r, err)
		return
	}

	// Look up taxon name for analytics; non-fatal if missing.
	var category string
	_ = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		taxon, tErr := d.CatalogService.GetTaxon(ctx, tx, product.TaxonID)
		if tErr == nil && taxon != nil {
			category = taxon.Name
		}
		return nil
	})

	// The Daily Grind choice: which cadence to start on, and the visitor's
	// code for the first-bag price. Best effort; the page works without.
	var offer *storefront.GrindOffer
	var popularPlan uuid.UUID
	var mostMembers bool
	if product.Subscribable && len(plans) > 0 && defaultPrice != nil {
		_ = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
			id, majority, popErr := d.SubscriptionService.PopularPlan(ctx, tx, plans)
			if popErr != nil {
				logging.FromContext(ctx).WarnContext(ctx, "product page: popular plan", "error", popErr)
			}
			popularPlan, mostMembers = id, majority
			offer = d.grindOffer(ctx, tx, r, discountedPrice(*defaultPrice, startingPlanPct(plans, popularPlan)))
			return nil
		})
	}

	ogImage := ""
	if len(media) > 0 {
		ogImage = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantHero)
	}
	props := storefront.ProductDetailProps{
		Product:           product,
		Media:             media,
		MediaConfig:       d.MediaConfig,
		Variants:          variantsWithPrices,
		Options:           options,
		VariantMap:        variantMap,
		DefaultPrice:      defaultPrice,
		DefaultSKU:        defaultSKU,
		CurrencyCode:      "USD",
		CartCount:         d.cartItemCountFromCookie(r),
		SubscriptionPlans: plans,
		Coffee:            coffeeAttrs,
		DealersChoice:     dealersChoice,
		PrevProduct:       prevNav,
		NextProduct:       nextNav,
		RoastBased:        roastBased,
		Category:          category,
		CanonicalURL:      d.BaseURL + r.URL.Path,
		OGImage:           ogImage,
		BaseURL:           d.BaseURL,

		DealersChoiceSizes:       dealersChoiceSizes,
		DealersChoiceDecafChoice: dealersChoiceDecafChoice,
		DealersChoiceGrind:       hasGrindOption(options),

		Offer:             offer,
		StartInDailyGrind: r.URL.Query().Get("mode") == "subscribe" || offer != nil,
		MostMembersPick:   mostMembers,
	}
	if popularPlan != uuid.Nil {
		props.DefaultPlanID = popularPlan.String()
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if IsHTMX(r) {
		storefront.ProductContent(props).Render(ctx, w) //nolint:errcheck
		return
	}
	storefront.ProductPage(props).Render(ctx, w) //nolint:errcheck
}

// robotsDisallow is the path list every robots.txt group carries. A crawler
// obeys only the most specific group that names it and ignores "*", so a named
// group that leaves a path out lets that crawler into it.
var robotsDisallow = []string{
	"/admin/",
	"/account/",
	"/cart",
	"/checkout",
	"/api/",
	"/auth/",
	"/webhooks/",
	"/wholesale/portal",
	"/wholesale/checkout",
	// Filter permutations: an infinite URL space with no index value.
	// /catalog itself and product detail pages stay crawlable.
	"/catalog?",
}

// robotsSlowCrawlers get their own group only to slow them down. They are AI
// crawlers, not search engines; no search crawler is named or blocked here.
var robotsSlowCrawlers = []string{"meta-externalagent", "GPTBot"}

// robotsTxt builds the robots.txt body.
func robotsTxt(baseURL string) string {
	var b strings.Builder
	disallow := func() {
		for _, p := range robotsDisallow {
			b.WriteString("Disallow: " + p + "\n")
		}
	}
	b.WriteString("User-agent: *\nAllow: /\n\n")
	disallow()
	for _, ua := range robotsSlowCrawlers {
		b.WriteString("\nUser-agent: " + ua + "\nCrawl-delay: 30\n")
		disallow()
	}
	b.WriteString("\nSitemap: " + baseURL + "/sitemap.xml\n")
	return b.String()
}

// handleRobotsTxt serves the robots.txt file.
func (d *Deps) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(robotsTxt(d.BaseURL))) //nolint:errcheck
}

// roastLevels lists the roast scale slugs in order from lightest to darkest.
// Mirrors storefront.roastLevelIndex without exporting it.
var roastLevels = []string{"light", "medium-light", "medium", "medium-dark", "dark"}

// roastIdx returns the 0-based index of a roast slug in roastLevels, or -1.
func roastIdx(level string) int {
	for i, l := range roastLevels {
		if l == level {
			return i
		}
	}
	return -1
}

// validRoast reports whether a roast slug is one of the recognized levels.
func validRoast(level string) bool {
	return roastIdx(level) >= 0
}

// findRoastNeighbors returns the nearest "lighter" and "darker" active products
// relative to the current roast level, excluding currentID. When the current
// product is at an extreme of the scale (lightest or darkest), it pulls a
// second pick from the available direction so the section still has two cards.
// Returns (nil, nil) when no neighbors exist at all.
func findRoastNeighbors(ctx context.Context, tx pgx.Tx, d *Deps, currentID uuid.UUID, currentRoast string) (*storefront.ProductNav, *storefront.ProductNav) {
	idx := roastIdx(currentRoast)
	if idx < 0 {
		return nil, nil
	}
	activeStatus := domain.ProductStatusActive

	// Returns the first non-excluded active product whose roast-level matches.
	pickAt := func(level string, exclude map[uuid.UUID]bool) *domain.Product {
		products, err := d.CatalogService.ListProducts(ctx, tx, store.ProductFilter{
			Status:     &activeStatus,
			Limit:      10,
			Attributes: []store.AttributeFilter{{KeySlug: "roast-level", Value: level}},
			Visibility: d.retailVisibility(),
		})
		if err != nil {
			return nil
		}
		for i := range products {
			if !exclude[products[i].ID] {
				return &products[i]
			}
		}
		return nil
	}

	exclude := map[uuid.UUID]bool{currentID: true}

	var lighter, darker *domain.Product
	var lighterLevel, darkerLevel string

	for i := idx - 1; i >= 0; i-- {
		if p := pickAt(roastLevels[i], exclude); p != nil {
			lighter = p
			lighterLevel = roastLevels[i]
			exclude[p.ID] = true
			break
		}
	}
	for i := idx + 1; i < len(roastLevels); i++ {
		if p := pickAt(roastLevels[i], exclude); p != nil {
			darker = p
			darkerLevel = roastLevels[i]
			exclude[p.ID] = true
			break
		}
	}

	// Edge of the scale: backfill the empty slot from the other direction so
	// the user still sees two coffees to consider.
	if lighter == nil && darker != nil {
		for i := idx + 1; i < len(roastLevels); i++ {
			if p := pickAt(roastLevels[i], exclude); p != nil {
				lighter = p
				lighterLevel = roastLevels[i]
				break
			}
		}
	} else if darker == nil && lighter != nil {
		for i := idx - 1; i >= 0; i-- {
			if p := pickAt(roastLevels[i], exclude); p != nil {
				darker = p
				darkerLevel = roastLevels[i]
				break
			}
		}
	}

	var leftNav, rightNav *storefront.ProductNav
	if lighter != nil {
		leftNav = buildProductNav(ctx, tx, d, *lighter)
		leftNav.RoastLevel = lighterLevel
	}
	if darker != nil {
		rightNav = buildProductNav(ctx, tx, d, *darker)
		rightNav.RoastLevel = darkerLevel
	}
	return leftNav, rightNav
}

// startingPlanPct is the discount of the plan the dropdown starts on: the
// popular one, else every 2 weeks, else the first (storefront.defaultPlan's
// order).
func startingPlanPct(plans []domain.SubscriptionPlan, popular uuid.UUID) int {
	for _, p := range plans {
		if p.ID == popular {
			return p.DiscountPct
		}
	}
	for _, p := range plans {
		if p.Interval == domain.SubscriptionIntervalEvery14Days {
			return p.DiscountPct
		}
	}
	if len(plans) > 0 {
		return plans[0].DiscountPct
	}
	return 0
}

// scaleNeighbor is one side of "Lighter or darker?" on the fixed scale: nil
// for the scale's end ("") or a coffee that is missing or off sale, so the
// page shows the one card that is real.
func scaleNeighbor(ctx context.Context, tx pgx.Tx, d *Deps, slug string) *storefront.ProductNav {
	if slug == "" {
		return nil
	}
	p, err := d.CatalogService.GetProductBySlug(ctx, tx, slug)
	if err != nil || p == nil || p.Status != domain.ProductStatusActive {
		return nil
	}
	nav := buildProductNav(ctx, tx, d, *p)
	if nav != nil && nav.Coffee != nil {
		nav.RoastLevel = nav.Coffee.RoastLevel
	}
	return nav
}

// buildProductNav returns a ProductNav for the prev/next links on the product
// detail page. Fetches the product's first media and serves its card variant.
// Returns nil on any media lookup error since navigation is non-critical chrome.
func buildProductNav(ctx context.Context, tx pgx.Tx, d *Deps, p domain.Product) *storefront.ProductNav {
	nav := &storefront.ProductNav{
		Title: p.Title,
		Slug:  p.Slug,
	}
	media, err := d.CatalogService.ListProductMedia(ctx, tx, p.ID)
	if err == nil && len(media) > 0 {
		nav.ThumbnailURL = d.MediaConfig.ProductImageURL(media[0].R2Key, mediapkg.VariantCard)
	}
	if vals, err := d.AttributeService.ListProductAttributeValues(ctx, tx, p.ID); err == nil {
		nav.Coffee = buildCoffeeAttrs(vals)
	}
	return nav
}

// bagSizeRe matches a variant option label that names a bag size: "12oz",
// "1lb", "5 lb", "340g".
var bagSizeRe = regexp.MustCompile(`(?i)^\d+(\.\d+)?\s*(oz|lbs?|g|kg)$`)

// bagSizeLabel picks the bag size out of a variant's option labels, which
// come back in no fixed order ("espresso · 1lb", "12oz · whole bean"). It
// returns "" when none of them is a size, so the card shows the price alone
// rather than a size it can't vouch for.
func bagSizeLabel(labels []string) string {
	for _, l := range labels {
		if l = strings.TrimSpace(l); bagSizeRe.MatchString(l) {
			return l
		}
	}
	return ""
}

// espressoOnly reports whether a coffee's brew methods are espresso and
// nothing else, which is how Rev It Up (ground for espresso only) is tagged.
func espressoOnly(methods []string) bool {
	if len(methods) == 0 {
		return false
	}
	for _, m := range methods {
		if !strings.EqualFold(strings.TrimSpace(m), "espresso") {
			return false
		}
	}
	return true
}

// seasonalAttr reports whether an attribute value marks its product seasonal:
// a limited run, sold while supplies last. Production's Coffee Profile set
// keys it is-seasonal (beside is-decaf); seasonal is the name this code first
// read, kept so either tag works, as Dealer's Choice accepts both of its decaf
// keys.
func seasonalAttr(v domain.ProductAttributeValue) bool {
	return (v.KeySlug == "is-seasonal" || v.KeySlug == "seasonal") && v.BoolValue()
}

// productCoffeeAttrs loads one product's coffee attributes, for the lines that
// need its stamps or its seasonal note. Nil when it has none (not a coffee).
func productCoffeeAttrs(ctx context.Context, tx pgx.Tx, d *Deps, productID uuid.UUID) (*storefront.CoffeeAttrs, error) {
	vals, err := d.AttributeService.ListProductAttributeValues(ctx, tx, productID)
	if err != nil {
		return nil, err
	}
	return buildCoffeeAttrs(vals), nil
}

// buildCoffeeAttrs converts product attribute values into a CoffeeAttrs for template rendering.
// Returns nil if no coffee-related attributes are found.
func buildCoffeeAttrs(vals []domain.ProductAttributeValue) *storefront.CoffeeAttrs {
	if len(vals) == 0 {
		return nil
	}
	attrs := &storefront.CoffeeAttrs{}
	found := false
	for _, v := range vals {
		switch v.KeySlug {
		case "roast-level":
			if v.Value != nil {
				attrs.RoastLevel = *v.Value
				found = true
			}
		case "process":
			if v.Value != nil {
				attrs.Process = *v.Value
				found = true
			}
		case "origin-type":
			if v.Value != nil {
				attrs.OriginType = *v.Value
				found = true
			}
		case "regions":
			if len(v.Values) > 0 {
				attrs.Regions = v.Values
				found = true
			}
		case "tasting-notes":
			if len(v.Values) > 0 {
				attrs.TastingNotes = v.Values
				found = true
			}
		case "body":
			if v.Value != nil {
				attrs.Body = *v.Value
				found = true
			}
		case "acidity":
			if v.Value != nil {
				attrs.Acidity = *v.Value
				found = true
			}
		case "sweetness":
			if v.Value != nil {
				attrs.Sweetness = *v.Value
				found = true
			}
		case "finish":
			if v.Value != nil {
				attrs.Finish = *v.Value
				found = true
			}
		case "brew-methods":
			if len(v.Values) > 0 {
				attrs.BrewMethods = v.Values
				attrs.IsEspressoOnly = espressoOnly(v.Values)
				found = true
			}
		case "is-blend":
			// Production keys blends with is-blend; origin-type above is the
			// name this code first read.
			if v.BoolValue() {
				attrs.OriginType = "blend"
				found = true
			}
		case "is-decaf":
			// Production's Coffee Profile set tags decaf with is-decaf; the
			// caffeine-level case below is the name this code first read.
			if v.BoolValue() {
				attrs.IsDecaf = true
				found = true
			}
		case "is-white-coffee":
			if v.BoolValue() {
				attrs.IsWhiteCoffee = true
				found = true
			}
		case "caffeine-level":
			if v.Value != nil && *v.Value == "decaf" {
				attrs.IsDecaf = true
				found = true
			}
		case "seasonal", "is-seasonal":
			if seasonalAttr(v) {
				attrs.IsSeasonal = true
				found = true
			}
		case "certifications":
			if len(v.Values) > 0 {
				attrs.Certifications = v.Values
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	return attrs
}
