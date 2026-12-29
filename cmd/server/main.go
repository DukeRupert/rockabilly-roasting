package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/dukerupert/hiri/docs"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/domain"
	"github.com/dukerupert/hiri/internal/emailtemplates"
	"github.com/dukerupert/hiri/internal/jobs"
	"github.com/dukerupert/hiri/internal/platform/audit"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/platform/build"
	"github.com/dukerupert/hiri/internal/platform/email"
	"github.com/dukerupert/hiri/internal/platform/geocode"
	"github.com/dukerupert/hiri/internal/platform/help"
	"github.com/dukerupert/hiri/internal/platform/logging"
	"github.com/dukerupert/hiri/internal/platform/media"
	"github.com/dukerupert/hiri/internal/platform/metrics"
	"github.com/dukerupert/hiri/internal/platform/newsletter"
	"github.com/dukerupert/hiri/internal/platform/payments"
	"github.com/dukerupert/hiri/internal/platform/quickbooks"
	"github.com/dukerupert/hiri/internal/platform/ratelimit"
	"github.com/dukerupert/hiri/internal/platform/routing"
	hiresentry "github.com/dukerupert/hiri/internal/platform/sentry"
	"github.com/dukerupert/hiri/internal/platform/sessions"
	"github.com/dukerupert/hiri/internal/platform/shipping"
	"github.com/dukerupert/hiri/internal/platform/turnstile"
	"github.com/dukerupert/hiri/internal/platform/vision"
	"github.com/dukerupert/hiri/internal/store"
	"github.com/dukerupert/hiri/internal/web"
)

func main() {
	// Before the logger, so LOG_LEVEL from a .env file applies to the bootstrap
	// logger too. godotenv never overrides a real environment variable, so the
	// second call inside run() is a no-op.
	_ = godotenv.Load()

	// A JSON default from the first instruction, so nothing — not a config
	// failure, not a library logging through slog.Default() during wiring —
	// escapes as plain text before buildLogger runs.
	slog.SetDefault(logging.New(logLevel()))

	if err := run(); err != nil {
		// Startup failures are logged like every other event: one JSON line on
		// stdout. Plain text on stderr would be the one line in the container's
		// output the shipping agent could not parse.
		//
		// run also returns here when a listener dies or shutdown times out, so
		// the message does not claim it was startup.
		slog.Error("server exited with an error", "error", err.Error())
		// run's own deferred flush has already happened, before this event
		// existed. Without this one the process is gone before it is sent.
		hiresentry.Flush(2 * time.Second)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Load .env file if present
	_ = godotenv.Load()

	// Sentry — must init before the logger so slog records can be forwarded.
	sentryEnabled, err := hiresentry.Init(hiresentry.Config{
		DSN:         os.Getenv("SENTRY_DSN"),
		Environment: os.Getenv("SENTRY_ENVIRONMENT"),
		// The version stamped into the binary, never an env var: a hand-set
		// SENTRY_RELEASE sat at v1.15.0 in production through v1.152.
		Release:          build.Version,
		TracesSampleRate: 0,
	})
	if err != nil {
		return fmt.Errorf("sentry init: %w", err)
	}
	if sentryEnabled {
		defer hiresentry.Flush(2 * time.Second)
	}

	// Logger — JSON to stdout, plus Sentry fanout when enabled.
	logger := buildLogger(sentryEnabled)
	slog.SetDefault(logger)
	logger.Info("starting hiri", "version", build.Version, "commit", build.Commit)
	if sentryEnabled {
		logger.Info("sentry enabled", "environment", os.Getenv("SENTRY_ENVIRONMENT"))
	}

	// Database
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	logger.Info("connected to database")

	// Demo mode adds buttons that write to clients and open their pages, and
	// swaps the mailer for one that delivers to a short list. A database has to
	// say it is a demo by name, so the switch cannot be thrown on a real shop.
	demoMode := os.Getenv("DEMO_MODE") == "true"
	if demoMode {
		if name := pool.Config().ConnConfig.Database; !strings.HasSuffix(name, "_demo") {
			return fmt.Errorf("DEMO_MODE needs a database whose name ends in _demo, not %q", name)
		}
		logger.Warn("demo mode is on: email goes only to DEMO_EMAIL_ALLOWLIST")
	}

	// Infrastructure
	auditWriter := audit.NewAuditWriter()
	metricsReg := metrics.NewRegistry()
	rateLimitStore := ratelimit.NewMemoryStore(5 * time.Minute)
	rateLimiter := ratelimit.NewLimiter(rateLimitStore)

	turnstileSiteKey := strings.TrimSpace(os.Getenv("TURNSTILE_SITE_KEY"))
	turnstileVerifier := turnstile.New(os.Getenv("TURNSTILE_SECRET_KEY"))
	if turnstileVerifier.Enabled() {
		logger.Info("turnstile verification enabled")
	} else {
		logger.Info("feature disabled", "feature", "turnstile verification", "reason", "TURNSTILE_SECRET_KEY is not set")
	}

	// Newsletter (listmonk). Forms post here rather than to listmonk directly
	// so the honeypot and rate limiter run before an address reaches the list.
	newsletterClient := newsletter.New(os.Getenv("LISTMONK_BASE_URL"), os.Getenv("LISTMONK_LIST_UUID"))
	if newsletterClient.Enabled() {
		logger.Info("newsletter signup enabled", "base_url", newsletterClient.BaseURL, "list", newsletterClient.ListUUID)
	} else {
		logger.Warn("feature disabled",
			"feature", "newsletter signup",
			"reason", "LISTMONK_BASE_URL/LISTMONK_LIST_UUID are not set",
			"effect", "the footer form accepts addresses without subscribing them")
	}

	// Configure trusted reverse proxy CIDRs for accurate client IP extraction.
	// Comma-separated list of CIDRs, e.g. "10.0.0.0/8,172.16.0.1/32".
	//
	// Deliberately no default. The correct value is the Docker network's actual
	// gateway, which drifts when the compose network is recreated — and a
	// trusted-proxy list broader than the real proxy is how IP spoofing gets
	// reintroduced (docs/security/rate-limiting-TODO.md item 1). A wrong or
	// missing value is instead made loud at request time: see
	// ratelimit.ClientIP, which reports a peer that forwards but is not
	// trusted.
	//
	// Set TRUSTED_PROXIES=none on a deployment that faces the internet
	// directly, where a caller could write the header itself. That silences
	// the report, because falling back to the socket address is correct there.
	proxyCIDRs := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))
	switch {
	case strings.EqualFold(proxyCIDRs, "none"):
		ratelimit.SetDirectlyExposed()
		logger.Info("trusted proxies disabled", "reason", "TRUSTED_PROXIES=none")
	case proxyCIDRs == "":
		logger.Warn("config incomplete",
			"setting", "TRUSTED_PROXIES",
			"effect", "the visitor's IP cannot be resolved behind a proxy, so every per-IP rate limit shares one bucket")
	default:
		cidrs := strings.Split(proxyCIDRs, ",")
		for i := range cidrs {
			cidrs[i] = strings.TrimSpace(cidrs[i])
		}
		if err := ratelimit.SetTrustedProxies(cidrs); err != nil {
			return fmt.Errorf("trusted proxies: %w", err)
		}
		logger.Info("trusted proxies configured", "cidrs", cidrs)
	}
	sessionStore := store.NewSessionStore()
	sessionMgr := sessions.NewManager(sessionStore)
	paymentProvider := payments.NewStripeProvider(
		os.Getenv("STRIPE_SECRET_KEY"),
		os.Getenv("STRIPE_WEBHOOK_SECRET"),
	)
	// Shipping label provider. Shippo is the active provider; EasyPost code
	// stays compiled (internal/platform/shipping/easypost.go) as a fallback.
	var labelProvider shipping.LabelProvider
	if key := os.Getenv("SHIPPO_API_KEY"); key != "" {
		// SHIPPO_LABEL_FORMAT controls the label_file_type Shippo returns
		// (PNG/PDF/PDF_4x6). Defaults to PNG — the format the merchant's label
		// printer prints cleanest. Invalid values fall back to the default.
		labelFormat := os.Getenv("SHIPPO_LABEL_FORMAT")
		if labelFormat == "" {
			labelFormat = "PNG"
		}
		if !shipping.ValidLabelFileType(labelFormat) {
			logger.Warn("config invalid",
				"setting", "SHIPPO_LABEL_FORMAT",
				"value", labelFormat,
				"allowed", shipping.AllowedLabelFileTypes,
				"fallback", "PNG")
			labelFormat = "PNG"
		}
		labelProvider = shipping.NewShippoProvider(key).WithDefaultLabelFileType(labelFormat)
		logger.Info("shippo label provider configured", "label_format", labelFormat)
		if os.Getenv("SHIPPO_WEBHOOK_SECRET") == "" {
			logger.Warn("feature disabled",
				"feature", "shippo tracking webhook",
				"reason", "SHIPPO_WEBHOOK_SECRET is not set")
		}
	} else {
		// Fall back to EasyPost for envs that haven't migrated yet. Once
		// every environment has SHIPPO_API_KEY set this branch can go.
		labelProvider = shipping.NewEasyPostProvider(os.Getenv("EASYPOST_API_KEY"))
	}
	shippoWebhookSecret := os.Getenv("SHIPPO_WEBHOOK_SECRET")
	var mailer email.Sender = email.NewPostmarkSender(os.Getenv("POSTMARK_SERVER_TOKEN"))
	if demoMode {
		mailer = email.NewAllowlist(mailer, os.Getenv("DEMO_EMAIL_ALLOWLIST"))
	}
	merchantTZName := os.Getenv("MERCHANT_TIMEZONE")
	if merchantTZName == "" {
		merchantTZName = "America/Los_Angeles"
	}
	merchantTZ, err := time.LoadLocation(merchantTZName)
	if err != nil {
		return fmt.Errorf("load MERCHANT_TIMEZONE %q: %w", merchantTZName, err)
	}
	logger.Info("merchant timezone configured", "tz", merchantTZName)

	// After the zone, not before: the renderer formats every date it prints in
	// it, so a renderer built first would silently render in UTC.
	emailRenderer, err := emailtemplates.New(merchantTZ)
	if err != nil {
		return fmt.Errorf("create email renderer: %w", err)
	}
	fromAddr := os.Getenv("EMAIL_FROM")
	baseURL := os.Getenv("BASE_URL")
	storeName := os.Getenv("STORE_NAME")
	staffEmail := os.Getenv("STAFF_NOTIFICATION_EMAIL")

	// Subscriptions renew at this hour (merchant-local) instead of each sub's
	// signup time-of-day, so the day's renewals batch into one pre-dawn window
	// and orders are ready for staff to fulfill in the morning. Default 2am.
	renewalAnchorHour := 2
	if raw := os.Getenv("RENEWAL_ANCHOR_HOUR"); raw != "" {
		h, convErr := strconv.Atoi(raw)
		if convErr != nil || h < 0 || h > 23 {
			return fmt.Errorf("RENEWAL_ANCHOR_HOUR must be an integer 0–23, got %q", raw)
		}
		renewalAnchorHour = h
	}
	logger.Info("subscription renewal anchor configured", "hour", renewalAnchorHour, "tz", merchantTZName)

	// Renewal notification emails (receipt, past-due, subscription-ended) that
	// would otherwise fire from the pre-dawn batch are held until this hour
	// (merchant-local) so customers aren't emailed at 2am. Default 8am. Daytime
	// renewals (e.g. manual admin "renew now") still email immediately.
	renewalEmailSendHour := 8
	if raw := os.Getenv("RENEWAL_EMAIL_SEND_HOUR"); raw != "" {
		h, convErr := strconv.Atoi(raw)
		if convErr != nil || h < 0 || h > 23 {
			return fmt.Errorf("RENEWAL_EMAIL_SEND_HOUR must be an integer 0–23, got %q", raw)
		}
		renewalEmailSendHour = h
	}
	logger.Info("renewal notification send hour configured", "hour", renewalEmailSendHour, "tz", merchantTZName)

	// Weekly wholesale order reminder — the "get your order in before the
	// cutoff" nudge migrated off the standalone Orderspace-era rr service.
	//
	// It carries its own timezone rather than reusing merchantTZ: the old
	// service ran this on America/Denver while the rest of this app defaults to
	// America/Los_Angeles, and changing MERCHANT_TIMEZONE to reconcile them
	// would also move the subscription renewal anchor. Unset means "merchant
	// local", which is the right default once the two agree.
	reminderTZ := merchantTZ
	reminderTZName := merchantTZName
	if raw := os.Getenv("ORDER_REMINDER_TIMEZONE"); raw != "" {
		loc, convErr := time.LoadLocation(raw)
		if convErr != nil {
			return fmt.Errorf("load ORDER_REMINDER_TIMEZONE %q: %w", raw, convErr)
		}
		reminderTZ, reminderTZName = loc, raw
	}
	reminderHour := 10
	if raw := os.Getenv("ORDER_REMINDER_HOUR"); raw != "" {
		h, convErr := strconv.Atoi(raw)
		if convErr != nil || h < 0 || h > 23 {
			return fmt.Errorf("ORDER_REMINDER_HOUR must be an integer 0–23, got %q", raw)
		}
		reminderHour = h
	}
	reminderWeekday := time.Friday
	if raw := os.Getenv("ORDER_REMINDER_WEEKDAY"); raw != "" {
		d, convErr := parseWeekday(raw)
		if convErr != nil {
			return convErr
		}
		reminderWeekday = d
	}
	// One high-entropy value in the environment, expanded into a distinct key
	// per feature that needs one. The per-feature variables below still win
	// when set: a running deployment must not have its keys change underneath
	// it, which would invalidate the links already sitting in customers'
	// inboxes and lock away the stored QuickBooks tokens. APP_SECRET is the
	// fallback for a deployment that never set them, not an override.
	appSecrets := auth.NewSecrets(os.Getenv("APP_SECRET"))

	// Signs the opt-out links in reminder emails. Unset means the reminder
	// falls back to "reply and we'll take you off the list" — safe, but manual,
	// so warn loudly rather than failing the boot.
	unsubscribeSecret := os.Getenv("UNSUBSCRIBE_SECRET")
	if strings.TrimSpace(unsubscribeSecret) == "" {
		derived, derr := appSecrets.Secret(auth.PurposeUnsubscribe)
		if derr != nil {
			return fmt.Errorf("derive unsubscribe key: %w", derr)
		}
		unsubscribeSecret = derived
	}
	unsubscribeSigner := auth.NewUnsubscribeSigner(unsubscribeSecret)
	if !unsubscribeSigner.Enabled() {
		logger.Warn("feature disabled",
			"feature", "reminder email opt-out link",
			"reason", "neither UNSUBSCRIBE_SECRET nor APP_SECRET is set",
			"effect", "reminder emails ask customers to reply instead")
	}

	// Signs the one-click links in transactional email — "switch to pickup" in
	// order confirmations, "undo this skip" in subscription skip notices. Falls back to
	// UNSUBSCRIBE_SECRET so this feature works on existing deployments without a
	// new variable — the token's purpose is inside the signed payload, so
	// sharing a key cannot let one link stand in for the other. Set
	// ORDER_ACTION_SECRET to rotate the two independently.
	//
	// Unset, orders and skips still work normally; the emails just omit the
	// one-click link and tell the customer to reply instead.
	orderActionSecret := os.Getenv("ORDER_ACTION_SECRET")
	if strings.TrimSpace(orderActionSecret) == "" {
		// The raw variable, not the possibly-derived value above: a deployment
		// that set UNSUBSCRIBE_SECRET has order links in the wild signed with
		// it, and this fallback is what keeps them verifying.
		orderActionSecret = os.Getenv("UNSUBSCRIBE_SECRET")
	}
	if strings.TrimSpace(orderActionSecret) == "" {
		derived, derr := appSecrets.Secret(auth.PurposeOrderAction)
		if derr != nil {
			return fmt.Errorf("derive order action key: %w", derr)
		}
		orderActionSecret = derived
	}
	orderActionSigner := auth.NewOrderActionSigner(orderActionSecret)
	if !orderActionSigner.Enabled() {
		logger.Warn("feature disabled",
			"feature", "one-click order action links",
			"reason", "none of ORDER_ACTION_SECRET, UNSUBSCRIBE_SECRET or APP_SECRET is set",
			"effect", "order confirmations omit the switch-to-pickup link and skip notices omit the undo link")
	}

	reminderScheduleNote := fmt.Sprintf("Sends automatically every %s at %s %s.",
		reminderWeekday, formatHour(reminderHour), reminderTZName)
	if os.Getenv("DISABLE_ORDER_REMINDERS") != "" {
		reminderScheduleNote = "Automatic sending is disabled on this deployment (DISABLE_ORDER_REMINDERS)."
	}

	// QuickBooks Online integration.
	//
	// Wired unconditionally. Which Intuit app the shop connects through lives
	// in the database now (migration 086), so it can change while the server
	// runs and cannot be read here — which means the workers, routes and
	// settings card below can no longer be gated on a boot-time environment
	// variable the way QB_CLIENT_ID used to gate them. The provider answers
	// "is QuickBooks configured" at the moment each caller asks, and returns
	// ErrNotConfigured when it is not.
	qbCredStore := store.NewQBCredentialStore()
	qbPreviewStore := store.NewQBPreviewStore()
	qbAppConfigStore := store.NewQBAppConfigStore()
	// The environment's fallback invoice item, read here so both the provider
	// and the worker registration below can see it.
	qbEnvSalesItemID := os.Getenv("QB_SALES_ITEM_ID")
	secureCookies := os.Getenv("INSECURE_COOKIES") != "true"
	qbHTTPClient := &http.Client{Timeout: 30 * time.Second}
	// TenantID: for single-tenant, use a fixed UUID or derive from config.
	// In a multi-tenant setup this would come from the request context.
	tenantID := tenantIDFromEnv()

	// The key that encrypts the QuickBooks secrets at rest — the OAuth tokens
	// and, since migration 086, the app credentials beside them. This is the
	// one QuickBooks secret that cannot move into the database, because it is
	// what protects what is in the database. It does not have to be
	// QuickBooks-specific though: an unset variable derives a key of its own
	// from APP_SECRET. An explicit QB_TOKEN_ENCRYPTION_KEY still wins, because
	// changing this key on a connected deployment makes the stored refresh
	// token undecryptable and the shop has to reconnect.
	//
	// It may end up nil, on a deployment that has neither variable and no
	// QuickBooks configuration to protect. Reaching for a stored row without
	// one is an error the provider raises by name.
	var qbEncKey []byte
	if qbEncKeyB64 := os.Getenv("QB_TOKEN_ENCRYPTION_KEY"); qbEncKeyB64 != "" {
		decoded, decodeErr := base64DecodeKey(qbEncKeyB64)
		if decodeErr != nil {
			return fmt.Errorf("decode QB_TOKEN_ENCRYPTION_KEY: %w", decodeErr)
		}
		qbEncKey = decoded
	} else {
		derived, derr := appSecrets.Key(auth.PurposeQBTokenEncryption, 32)
		if derr != nil {
			return fmt.Errorf("derive quickbooks token encryption key: %w", derr)
		}
		qbEncKey = derived
	}

	// The redirect URI is this host plus a route this binary registers, so
	// derive it from BASE_URL rather than making a deployment restate it and
	// risk the two drifting apart. QB_REDIRECT_URI stays as an override for
	// the case where the public hostname Intuit was given is not the one the
	// rest of the app links to.
	qbRedirectURI := os.Getenv("QB_REDIRECT_URI")
	if strings.TrimSpace(qbRedirectURI) == "" {
		qbRedirectURI = quickbooks.DefaultRedirectURI(baseURL)
	}

	// What the environment supplies, used only when no configuration has been
	// saved in the admin. It keeps deployments that predate the settings form
	// connected across the migration that introduced it.
	qbEnvConfig := quickbooks.AppConfig{
		ClientID:        os.Getenv("QB_CLIENT_ID"),
		ClientSecret:    os.Getenv("QB_CLIENT_SECRET"),
		WebhookVerifier: os.Getenv("QB_WEBHOOK_VERIFIER_TOKEN"),
		Environment:     os.Getenv("QB_ENVIRONMENT"),
	}
	// A deployment still configured by the environment is held to the same
	// checks it was before: these are conditions it can do nothing about at
	// runtime, so failing the boot is still right for them. A deployment
	// configured from the admin reaches none of this — its equivalents are
	// form validation, where a staffer can actually fix them.
	if qbEnvConfig.ClientID != "" {
		if qbEnvConfig.WebhookVerifier == "" {
			return fmt.Errorf("QB_WEBHOOK_VERIFIER_TOKEN is required when QB_CLIENT_ID is set")
		}
		if len(qbEncKey) == 0 {
			return fmt.Errorf("QB_TOKEN_ENCRYPTION_KEY or APP_SECRET is required when QB_CLIENT_ID is set")
		}
		if qbRedirectURI == "" {
			return fmt.Errorf("BASE_URL or QB_REDIRECT_URI is required when QB_CLIENT_ID is set")
		}
		// Not fatal. The item invoices bill against is chosen in the admin now
		// (migration 079), and it cannot be chosen before the shop has
		// connected and we can list that company's items — so refusing to boot
		// without it made the first deploy of a new connection impossible to
		// do honestly: you had to invent an ID, connect, look up the real one,
		// and redeploy. An unset item now fails the invoice job with a message
		// naming the setting, which is visible in the admin instead of in a
		// crash loop.
		if qbEnvSalesItemID == "" {
			logger.Warn("config incomplete",
				"setting", "QB_SALES_ITEM_ID",
				"effect", "wholesale invoicing cannot bill until an item is chosen under Settings > Integrations")
		}
		logger.Info("quickbooks configured from the environment", "environment", qbEnvConfig.Environment)
	}

	qbProvider := quickbooks.NewProvider(quickbooks.ProviderConfig{
		Pool:           pool,
		AppConfigs:     qbAppConfigStore,
		Credentials:    qbCredStore,
		TenantID:       tenantID,
		EncryptionKey:  qbEncKey,
		RedirectURI:    qbRedirectURI,
		EnvFallback:    qbEnvConfig,
		SalesItemID:    qbEnvSalesItemID,
		ShippingItemID: os.Getenv("QB_SHIPPING_ITEM_ID"),
		HTTPClient:     qbHTTPClient,
		SecureCookies:  secureCookies,
	})

	// Media (R2 storage + Cloudflare Image Transformations)
	mediaConfig := &media.Config{
		MediaBaseURL: os.Getenv("MEDIA_BASE_URL"),
	}
	r2Client, err := media.NewR2Client(ctx, media.R2Config{
		AccountID:       os.Getenv("R2_ACCOUNT_ID"),
		AccessKeyID:     os.Getenv("R2_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("R2_SECRET_ACCESS_KEY"),
		Bucket:          os.Getenv("R2_BUCKET"),
	})
	if err != nil {
		return fmt.Errorf("create r2 client: %w", err)
	}

	// Stores
	orderStore := store.NewOrderStore(metricsReg)
	customerStore := store.NewCustomerStore()
	catalogStore := store.NewCatalogStore()
	subscriptionStore := store.NewSubscriptionStore(metricsReg)
	fulfillmentStore := store.NewFulfillmentStore()
	shippingStore := store.NewShippingStore()
	boxPresetStore := store.NewBoxPresetStore()
	webhookStore := store.NewWebhookStore()
	discountStore := store.NewDiscountStore()
	pricingStore := store.NewPricingStore()
	cartStore := store.NewCartStore()
	settingsStore := store.NewSettingsStore()
	attributeStore := store.NewAttributeStore()
	auditStore := store.NewAuditStore()
	staffStore := store.NewStaffStore()
	priceListStore := store.NewPriceListStore()
	invoiceStore := store.NewInvoiceStore()
	magicLinkStore := store.NewMagicLinkStore()
	staffInviteTokenStore := store.NewStaffInviteTokenStore()
	customerUserStore := store.NewCustomerUserStore()
	announcementStore := store.NewAnnouncementStore()
	moduleStore := store.NewModuleStore()
	equipmentStore := store.NewEquipmentStore()
	serviceTicketStore := store.NewServiceTicketStore()
	servicePlanStore := store.NewServicePlanStore()
	customerUserInviteTokenStore := store.NewCustomerUserInviteTokenStore()
	geocodeStore := store.NewGeocodeStore(metricsReg)
	routeStore := store.NewRouteStore(metricsReg)

	// Email environment shared by every service that sends transactional email.
	emailEnv := app.EmailEnv{
		Mailer:     mailer,
		Renderer:   emailRenderer,
		FromAddr:   fromAddr,
		BaseURL:    baseURL,
		StoreName:  storeName,
		StaffEmail: staffEmail,
	}

	// Services. Those that send email have email-capable variants attached via WithEmail.
	catalogSvc := app.NewCatalogService(catalogStore, customerStore, auditWriter, metricsReg).
		WithSubscriptions(subscriptionStore)
	orderSvc := app.NewOrderService(orderStore, auditWriter, metricsReg).
		WithEmail(emailEnv, customerStore, customerUserStore, catalogStore, subscriptionStore).
		WithShipments(shippingStore).
		WithDiscounts(discountStore).
		WithPricing(pricingStore).
		WithOrderActionSigner(orderActionSigner).
		WithQBPreviews(qbPreviewStore, settingsStore).
		WithMerchantTZ(merchantTZ)
	customerSvc := app.NewCustomerService(customerStore, auditWriter, metricsReg)
	subscriptionSvc := app.NewSubscriptionService(subscriptionStore, orderStore, auditWriter, metricsReg).
		WithEmail(emailEnv, customerStore, catalogStore).
		WithCatalog(catalogStore, pricingStore).
		WithRenewalAnchor(merchantTZ, renewalAnchorHour).
		WithOrderActionSigner(orderActionSigner)
	fulfillmentSvc := app.NewFulfillmentService(fulfillmentStore, shippingStore, orderStore, boxPresetStore, customerStore, catalogStore, labelProvider, auditWriter, metricsReg)
	dealersChoiceSvc := app.NewDealersChoiceService(store.NewPickStore(metricsReg), orderStore, catalogStore, auditWriter)
	discountSvc := app.NewDiscountService(discountStore, auditWriter, metricsReg)
	// A new member's confirmation email carries their referral link.
	orderSvc.WithReferrals(discountSvc)
	// Built before the checkout, which prices every order through it.
	pricingSvc := app.NewPricingService(pricingStore, customerStore).
		WithSettings(settingsStore)
	checkoutSvc := app.NewCheckoutService(orderStore, customerStore, discountStore, settingsStore, shippingStore, paymentProvider, pricingSvc, auditWriter, metricsReg).
		WithMerchantTZ(merchantTZ).
		WithDeliveryRoutes(routeStore)
	cartSvc := app.NewCartService(cartStore, catalogStore, pricingSvc, catalogSvc)
	authSvc := app.NewAuthService(staffStore, customerStore, customerUserStore, magicLinkStore, staffInviteTokenStore, customerUserInviteTokenStore, sessionMgr, auditWriter, metricsReg).
		WithEmail(emailEnv)
	customerUserSvc := app.NewCustomerUserService(customerStore, customerUserStore, sessionMgr, auditWriter, metricsReg).
		WithEmail(emailEnv, authSvc)
	staffSvc := app.NewStaffService(staffStore, auditWriter, metricsReg).
		WithEmail(emailEnv, authSvc)
	renewalSvc := app.NewRenewalService(subscriptionStore, orderStore, customerStore, pricingStore, shippingStore, paymentProvider, auditWriter, metricsReg).
		WithTaxCalc(settingsStore, catalogStore).
		WithRenewalAnchor(merchantTZ, renewalAnchorHour).
		WithMerchantTZ(merchantTZ)
	wholesaleSvc := app.NewWholesaleService(customerStore, customerUserStore, catalogStore, orderStore, cartStore, auditWriter, metricsReg).
		WithEmail(emailEnv, authSvc).
		WithUnsubscribeSigner(unsubscribeSigner).
		WithDeliverySchedule(shippingStore, merchantTZ)
	announcementSvc := app.NewAnnouncementService(announcementStore, customerStore, customerUserStore, auditWriter, metricsReg).
		WithEmail(emailEnv).
		WithUnsubscribeSigner(unsubscribeSigner)
	// Optional feature modules. The enabled set is cached in memory, so it has
	// to be loaded before anything serves — an unloaded cache reads as "every
	// module off", which would hide a section the merchant switched on.
	moduleSvc := app.NewModuleService(moduleStore, auditWriter)
	if err := store.Tx(ctx, pool, func(tx pgx.Tx) error {
		return moduleSvc.Refresh(ctx, tx)
	}); err != nil {
		return fmt.Errorf("load feature modules: %w", err)
	}
	equipmentSvc := app.NewEquipmentService(equipmentStore, auditWriter)
	serviceTicketSvc := app.NewServiceTicketService(serviceTicketStore, equipmentStore, auditWriter).
		WithNotifications(emailEnv, customerStore, moduleSvc, metricsReg).
		WithSettings(settingsStore)
	servicePlanSvc := app.NewServicePlanService(servicePlanStore, equipmentStore, auditWriter).
		WithScheduling(serviceTicketSvc, moduleSvc, metricsReg)
	technicianStore := store.NewTechnicianStore()
	technicianSvc := app.NewTechnicianService(technicianStore, auditWriter)
	serviceContactEmail := os.Getenv("SERVICE_CONTACT_EMAIL")
	if serviceContactEmail == "" {
		serviceContactEmail = emailtemplates.ContactEmail
	}
	serviceNoticeSvc := app.NewServiceNoticeService(app.ServiceNoticeDeps{
		Notices: store.NewServiceNoticeStore(), Technicians: technicianStore,
		Customers: customerStore, Users: customerUserStore, Settings: settingsStore,
		Plans: servicePlanSvc, Tickets: serviceTicketSvc, Modules: moduleSvc,
		Audit: auditWriter, Metrics: metricsReg, Signer: orderActionSigner,
		Email: emailEnv, ContactEmail: serviceContactEmail,
	})
	// Nameplate scanning needs a key; keeping the photos needs R2. Each works,
	// or is left out, on its own.
	categories := make([]string, 0, len(domain.EquipmentCategories()))
	for _, c := range domain.EquipmentCategories() {
		categories = append(categories, string(c))
	}
	nameplateReader := vision.NewNameplateReader(os.Getenv("ANTHROPIC_API_KEY"), categories, domain.EquipmentMakes())
	if !nameplateReader.Enabled() {
		logger.Warn("feature disabled", "feature", "nameplate scanning", "reason", "ANTHROPIC_API_KEY is empty")
	}
	var nameplatePhotos app.PhotoStore
	if os.Getenv("R2_ACCOUNT_ID") != "" {
		nameplatePhotos = r2Client
	}
	nameplateSvc := app.NewNameplateService(nameplateReader, nameplatePhotos)
	whiteLabelSvc := app.NewWhiteLabelService(catalogSvc, pricingSvc, catalogStore, attributeStore, customerStore, auditWriter, metricsReg).
		WithEmail(emailEnv, authSvc)
	attributeSvc := app.NewAttributeService(attributeStore, auditWriter, metricsReg)
	invoiceSvc := app.NewInvoiceService(invoiceStore, orderStore, auditWriter, metricsReg).
		WithEmail(emailEnv, customerStore)
	priceListSvc := app.NewPriceListService(priceListStore, auditWriter, metricsReg).
		WithSettings(settingsStore)
	// Delivery route planning. Both externals degrade to a clear error rather
	// than a wrong answer: an empty geocoding key serves whatever is already
	// cached and refuses new lookups, and an empty OSRM URL refuses to plan
	// rather than handing a driver an unoptimized route that looks fine.
	geocodingSvc := app.NewGeocodingService(geocodeStore, geocode.NewGoogleGeocoder(os.Getenv("GOOGLE_GEOCODING_API_KEY"))).
		WithMetrics(metricsReg).
		WithOrigin(shippingStore)
	osrmClient := routing.NewClient(os.Getenv("OSRM_BASE_URL"))
	routeSvc := app.NewRouteService(orderStore, customerStore, shippingStore, geocodingSvc, osrmClient).
		WithPersistence(routeStore, auditWriter).
		WithOrderService(orderSvc).
		WithMetrics(metricsReg)
	if !osrmClient.Enabled() {
		logger.Warn("feature disabled", "feature", "delivery route planning", "reason", "OSRM_BASE_URL is empty")
	}

	auditQuerySvc := app.NewAuditQueryService(auditStore)
	webhookSvc := app.NewWebhookService(webhookStore)

	// River job workers. Email workers are thin delegators over the services above.
	workers := river.NewWorkers()
	river.AddWorker(workers, jobs.NewSubscriptionRenewalWorker(renewalSvc, pool, metricsReg))
	river.AddWorker(workers, jobs.NewBatchRenewalWorker(renewalSvc, pool, metricsReg))
	river.AddWorker(workers, jobs.NewMagicLinkSendWorker(authSvc, pool))
	river.AddWorker(workers, jobs.NewCustomerUserInviteSendWorker(customerUserSvc, pool))
	river.AddWorker(workers, jobs.NewNewsletterSubscribeWorker(customerSvc, pool, newsletterClient))
	river.AddWorker(workers, jobs.NewPasswordResetSendWorker(authSvc, pool))
	river.AddWorker(workers, jobs.NewEmailVerifySendWorker(authSvc, pool))
	river.AddWorker(workers, jobs.NewInvoiceSendWorker(invoiceSvc, pool))
	river.AddWorker(workers, jobs.NewWholesaleApplicationNotifyWorker(wholesaleSvc, pool))
	river.AddWorker(workers, jobs.NewWholesaleApprovedWorker(wholesaleSvc, pool))
	river.AddWorker(workers, jobs.NewWholesaleSuspendedWorker(wholesaleSvc, pool))
	river.AddWorker(workers, jobs.NewWhiteLabelInviteWorker(whiteLabelSvc, pool))
	river.AddWorker(workers, jobs.NewStaffInviteWorker(staffSvc, pool))
	river.AddWorker(workers, jobs.NewWhiteLabelSubmittedWorker(whiteLabelSvc, pool))
	river.AddWorker(workers, jobs.NewOrderConfirmEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewOrderUpdatedEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionConfirmEmailWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionRenewalReceiptWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionPastDueWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionCancelledWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionSkippedWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionSkipUndoneWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionResumedWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionChangedWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewSubscriptionDunningEndedWorker(subscriptionSvc, pool))
	river.AddWorker(workers, jobs.NewRefundConfirmationWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewStripeWebhookWorker(webhookSvc, pool, metricsReg))
	river.AddWorker(workers, jobs.NewOrderShippedEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewOrderReadyForPickupEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewOrderOutForDeliveryEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewInvoicePaidEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewInvoicePastDueEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewR2ImageDeleteWorker(r2Client))
	river.AddWorker(workers, jobs.NewStoreLabelToR2Worker(fulfillmentSvc, pool, r2Client))
	river.AddWorker(workers, jobs.NewPollLabelRefundWorker(fulfillmentSvc, pool))
	river.AddWorker(workers, jobs.NewShippoTrackingUpdateWorker(fulfillmentSvc, orderSvc, pool))
	river.AddWorker(workers, jobs.NewAbandonedOrderCleanupWorker(orderSvc, pool, paymentProvider))
	river.AddWorker(workers, jobs.NewShippedOrderAutoDeliverWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewFirstDeliveryEmailWorker(orderSvc, pool))
	river.AddWorker(workers, jobs.NewRenewalHeadsUpWorker(subscriptionSvc, pool, merchantTZ))
	river.AddWorker(workers, jobs.NewOrderReminderWorker(wholesaleSvc, pool))
	river.AddWorker(workers, jobs.NewWholesaleNoticeWorker(wholesaleSvc, pool))
	river.AddWorker(workers, jobs.NewAnnouncementDispatchWorker(announcementSvc, pool))
	river.AddWorker(workers, jobs.NewAnnouncementSendWorker(announcementSvc, pool))
	river.AddWorker(workers, jobs.NewServiceStaleSweepWorker(serviceTicketSvc, pool))
	river.AddWorker(workers, jobs.NewServiceMaintenanceSweepWorker(servicePlanSvc, serviceNoticeSvc, pool, merchantTZ))
	river.AddWorker(workers, jobs.NewServiceNoticeWorker(serviceNoticeSvc, pool))
	river.AddWorker(workers, jobs.NewServiceNoticeReplyWorker(serviceNoticeSvc, pool))
	river.AddWorker(workers, jobs.NewServiceTicketOpenedWorker(serviceTicketSvc, pool))

	// QB workers are registered after the river client is created (they need it for job chaining)
	// See below after riverClient creation.

	// Periodic jobs.
	periodicJobs := []*river.PeriodicJob{
		// Cancel orders that were pre-created at PI time but never had
		// payment confirmed (customer closed browser, etc.). The sweep
		// cancels each order's PaymentIntent at Stripe first: a card PI left
		// in requires_payment_method never expires on its own and stays
		// payable.
		river.NewPeriodicJob(
			river.PeriodicInterval(1*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.AbandonedOrderCleanupArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 1 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),
		// Mark long-shipped orders delivered. Carrier delivery is never reported
		// for legacy orders (no shipments rows) and can be missed for live ones
		// (dropped Shippo webhook), so without this they sit in the fulfillment
		// dashboard's "shipped" bucket forever. RunOnStart clears the standing
		// backlog as soon as this ships; daily thereafter is plenty.
		river.NewPeriodicJob(
			river.PeriodicInterval(24*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.ShippedOrderAutoDeliverArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: true},
		),
		// Digest the service tickets that have gone quiet. Daily, and no
		// RunOnStart: a deploy must not mail staff an unscheduled digest, and
		// the worker returns early anyway on instances without the equipment
		// service module. ByPeriod matches the interval so a re-enqueue inside
		// the same day is dropped rather than sending twice.
		river.NewPeriodicJob(
			river.PeriodicInterval(24*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.ServiceStaleSweepArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),

		// Sweep the preventive maintenance schedule: backfill occurrences, book
		// the covered work that has come due, publish the gauges. No RunOnStart
		// — the booking half opens real tickets, and a deploy is not a reason
		// for a customer's machine to acquire a scheduled visit.
		//
		// 03:00 merchant time, on a wall-clock schedule rather than a 24h
		// interval. The docs promise covered work books itself overnight, and
		// PeriodicInterval anchors to process start — it would have made
		// "overnight" mean "whenever we last deployed", which for a job that
		// opens customer tickets is a promise the wiring could not keep.
		//
		// 03:00 rather than the more obvious 02:00 because 02:00 is the hour US
		// DST deletes each spring: it does not exist on the changeover day, and
		// asking for it yields whatever the library normalises a non-existent
		// local time to. 03:00 occurs exactly once on both changeover days.
		river.NewPeriodicJob(
			jobs.NewDailySchedule(3, 0, merchantTZ),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.ServiceMaintenanceSweepArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),
		// The renewal heads-up, three days before each renewal, at the hour
		// customer notifications go out. No RunOnStart: a deploy must not send
		// a batch at an odd hour. Each subscription is marked for its renewal
		// date, so a second run the same day sends nothing new.
		river.NewPeriodicJob(
			jobs.NewDailySchedule(renewalEmailSendHour, 0, merchantTZ),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.RenewalHeadsUpArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{ByPeriod: 24 * time.Hour},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		),
	}
	// Weekly wholesale order reminder. No RunOnStart — a deploy must never
	// fire an unscheduled blast at the whole active wholesale list; the send
	// only happens when the schedule genuinely comes round.
	if os.Getenv("DISABLE_ORDER_REMINDERS") == "" {
		periodicJobs = append(periodicJobs, river.NewPeriodicJob(
			jobs.NewWeeklySchedule(reminderWeekday, reminderHour, 0, reminderTZ),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.OrderReminderSchedulerArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		))
		logger.Info("wholesale order reminder scheduled",
			"weekday", reminderWeekday.String(), "hour", reminderHour, "tz", reminderTZName)
	} else {
		logger.Warn("feature disabled", "feature", "wholesale order reminders", "reason", "DISABLE_ORDER_REMINDERS is set")
	}
	// Subscription renewal scheduler — scans for due subscriptions every minute
	// and enqueues renewal charges (which call Stripe). Defaults on so staging
	// and prod always renew; set DISABLE_RENEWAL_SCHEDULER in local dev to stop
	// it firing on boot against whatever Stripe key is configured.
	if os.Getenv("DISABLE_RENEWAL_SCHEDULER") == "" {
		periodicJobs = append(periodicJobs, river.NewPeriodicJob(
			river.PeriodicInterval(1*time.Minute),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.RenewalSchedulerArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 1 * time.Minute,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: true},
		))
	} else {
		logger.Warn("feature disabled", "feature", "subscription renewal scheduler", "reason", "DISABLE_RENEWAL_SCHEDULER is set")
	}
	{
		// Reconcile open wholesale QB invoices daily. This is the safety net for
		// missed Intuit webhooks and the detector that flips unpaid invoices to
		// overdue and sends the milestone past-due reminders.
		periodicJobs = append(periodicJobs, river.NewPeriodicJob(
			river.PeriodicInterval(24*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.ReconcileQBInvoicesArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		))
		// Summarise what shadow billing would have done, Monday mornings. The
		// worker checks the mode itself, so this stays registered on a live
		// shop and simply sends nothing — returning to shadow for another
		// proof period does not need a redeploy.
		//
		// A calendar schedule, not PeriodicInterval(7*24h): an interval is
		// measured from process start, so with RunOnStart off every deploy
		// would reset the clock and a shop that ships more than weekly — this
		// one — would never see a digest at all. That is precisely the window
		// a proof period occupies. ByPeriod still guards against two instances
		// both firing when the hour comes round.
		periodicJobs = append(periodicJobs, river.NewPeriodicJob(
			jobs.NewWeeklySchedule(time.Monday, 8, 0, merchantTZ),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.QBShadowDigestArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 7 * 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		))
		// Watch the QB refresh token daily. Intuit expires it 100 days after
		// its last use; if it lapses, every QB job stalls until someone
		// reconnects — warn staff before that happens, not after. No
		// RunOnStart: restarts straddling a UTC ByPeriod boundary would
		// double-send the daily alert.
		periodicJobs = append(periodicJobs, river.NewPeriodicJob(
			river.PeriodicInterval(24*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) {
				return jobs.CheckQBTokenArgs{}, &river.InsertOpts{
					UniqueOpts: river.UniqueOpts{
						ByPeriod: 24 * time.Hour,
					},
				}
			},
			&river.PeriodicJobOpts{RunOnStart: false},
		))
	}

	// River client — we create it first, then pass it to the scheduler worker
	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: 10},
		},
		Workers:      workers,
		PeriodicJobs: periodicJobs,
		// Without this River builds its own slog text handler on stdout, so the
		// container emitted two formats interleaved — the exact mixed-output
		// failure the logging standard's §5.2 forbids.
		Logger: logger,
		// Job failures alert engineering rather than surfacing to staff — see
		// jobs.ErrorHandler.
		ErrorHandler: jobs.NewErrorHandler(logger),
	})
	if err != nil {
		return fmt.Errorf("create river client: %w", err)
	}

	// Now that the river client exists, attach the enqueuer to services that
	// fan out jobs from inside their own transactions (e.g. renewal-receipt
	// and past-due email enqueues atomic with the renewal write).
	enqueuer := jobs.NewEnqueuer(riverClient).WithQuietHours(merchantTZ, renewalEmailSendHour)
	renewalSvc.WithJobEnqueuer(enqueuer)
	// Job health reads River's own table and hands discarded jobs back through
	// the same enqueuer, so it can only be built once the client exists.
	jobHealthSvc := app.NewJobHealthService(store.NewJobStore(), enqueuer, auditWriter)
	checkoutSvc.WithCheckoutConfirmDeps(cartStore, enqueuer)
	orderSvc.WithEnqueuer(enqueuer)
	// Stripe events are processed by a River job (see jobs.StripeWebhookWorker),
	// and staff refunds go through Stripe from the order service.
	webhookSvc.WithProcessing(orderSvc, checkoutSvc, subscriptionSvc, enqueuer, paymentProvider)
	orderSvc.WithRefunds(paymentProvider, auditStore)
	// Staff revising an unpaid order before it is packed or invoiced;
	// it emails the customer through the same enqueuer.
	orderRevisionSvc := app.NewOrderRevisionService(orderStore, customerStore, catalogStore, settingsStore, invoiceStore, pricingSvc, auditWriter).
		WithEnqueuer(enqueuer)
	// Staff typing in an order a customer gave them.
	orderEntrySvc := app.NewOrderEntryService(orderRevisionSvc, customerSvc, shippingStore, merchantTZ)
	announcementSvc.WithJobEnqueuer(enqueuer)
	serviceNoticeSvc.WithEnqueuer(enqueuer)

	// Register scheduler worker (needs the client for transactional inserts)
	river.AddWorker(workers, jobs.NewRenewalSchedulerWorker(subscriptionSvc, pool, riverClient, metricsReg))
	river.AddWorker(workers, jobs.NewSeasonalFollowOnWorker(subscriptionSvc, pool, riverClient))
	river.AddWorker(workers, jobs.NewOrderReminderSchedulerWorker(wholesaleSvc, pool, riverClient, metricsReg))

	// BuyLabel needs the river client to enqueue the StoreLabelToR2 follow-up
	// job atomically with the shipment write.
	river.AddWorker(workers, jobs.NewBuyLabelWorker(fulfillmentSvc, pool, riverClient))

	// Register QB workers (need riverClient for job chaining). Registered
	// whether or not QuickBooks is configured: the configuration can arrive
	// after boot now, and a worker that was never registered would leave any
	// job enqueued in the meantime stuck in River with no worker to run it.
	{
		river.AddWorker(workers, jobs.NewEnsureQBCustomerWorker(customerStore, settingsStore, qbProvider, auditWriter, pool, riverClient, metricsReg))
		river.AddWorker(workers, jobs.NewCreateQBInvoiceWorker(orderStore, customerStore, catalogStore, settingsStore, qbPreviewStore, qbEnvSalesItemID, qbProvider, merchantTZ, auditWriter, pool, riverClient, metricsReg))
		river.AddWorker(workers, jobs.NewSendQBInvoiceWorker(qbProvider, auditWriter, pool, riverClient, metricsReg))
		river.AddWorker(workers, jobs.NewQBInvoiceAlertEmailWorker(orderSvc, pool))
		river.AddWorker(workers, jobs.NewQBShadowDigestWorker(orderSvc, pool))
		river.AddWorker(workers, jobs.NewCheckQBTokenWorker(qbCredStore, tenantIDFromEnv(), orderSvc, pool, metricsReg))
		river.AddWorker(workers, jobs.NewProcessQBInvoiceUpdateWorker(orderSvc, qbProvider, pool, metricsReg))
		river.AddWorker(workers, jobs.NewReconcileQBInvoicesWorker(orderSvc, qbProvider, pool, metricsReg))
		river.AddWorker(workers, jobs.NewSyncQBCustomerWorker(customerStore, settingsStore, qbProvider, auditWriter, pool, metricsReg))
		river.AddWorker(workers, jobs.NewSyncQBPaymentWorker(orderStore, customerStore, settingsStore, qbProvider, auditWriter, pool, metricsReg))
	}

	// Run River migrations
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), nil)
	if err != nil {
		return fmt.Errorf("create river migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("river migrate: %w", err)
	}
	logger.Info("river migrations complete")

	// Start River client
	if err := riverClient.Start(ctx); err != nil {
		return fmt.Errorf("start river client: %w", err)
	}
	logger.Info("river workers started")

	// Background metrics collectors
	metrics.CollectPoolMetrics(ctx, metricsReg, pool, 15*time.Second)
	metrics.CollectRiverMetrics(ctx, metricsReg, pool, 15*time.Second)
	metrics.CollectSubscriptionMetrics(ctx, metricsReg, pool, 60*time.Second)

	// Help documentation
	helpRegistry, err := help.New(docs.GuideFS)
	if err != nil {
		return fmt.Errorf("create help registry: %w", err)
	}
	logger.Info("help articles loaded")

	// Router
	deps := &web.Deps{
		Pool:                   pool,
		Logger:                 logger,
		Metrics:                metricsReg,
		Sessions:               sessionMgr,
		OrderService:           orderSvc,
		OrderRevisionService:   orderRevisionSvc,
		OrderEntryService:      orderEntrySvc,
		RouteService:           routeSvc,
		CustomerService:        customerSvc,
		CatalogService:         catalogSvc,
		CheckoutService:        checkoutSvc,
		FulfillmentService:     fulfillmentSvc,
		DealersChoiceService:   dealersChoiceSvc,
		SubscriptionService:    subscriptionSvc,
		DiscountService:        discountSvc,
		AuthService:            authSvc,
		CustomerUserService:    customerUserSvc,
		StaffService:           staffSvc,
		APITokenService:        app.NewAPITokenService(store.NewAPITokenStore(), staffStore, auditWriter),
		APIIdempotency:         app.NewAPIIdempotencyService(store.NewAPIIdempotencyStore()),
		PricingService:         pricingSvc,
		CartService:            cartSvc,
		WholesaleService:       wholesaleSvc,
		WhiteLabelService:      whiteLabelSvc,
		AttributeService:       attributeSvc,
		InvoiceService:         invoiceSvc,
		PriceListService:       priceListSvc,
		AuditQueryService:      auditQuerySvc,
		WebhookService:         webhookSvc,
		JobHealthService:       jobHealthSvc,
		AuditWriter:            auditWriter,
		PaymentProvider:        paymentProvider,
		RiverClient:            riverClient,
		AnnouncementService:    announcementSvc,
		ModuleService:          moduleSvc,
		EquipmentService:       equipmentSvc,
		ServiceTicketService:   serviceTicketSvc,
		ServicePlanService:     servicePlanSvc,
		ServiceNoticeService:   serviceNoticeSvc,
		TechnicianService:      technicianSvc,
		NameplateService:       nameplateSvc,
		DemoMode:               demoMode,
		Enqueuer:               enqueuer,
		R2Client:               r2Client,
		MediaConfig:            mediaConfig,
		DailyGrindVideoBaseURL: dailyGrindVideoBaseURL(os.Getenv("DAILY_GRIND_VIDEO_BASE_URL")),
		QB:                     qbProvider,
		ShippoWebhookSecret:    shippoWebhookSecret,
		HelpRegistry:           helpRegistry,
		RateLimiter:            rateLimiter,
		TurnstileVerifier:      turnstileVerifier,
		TurnstileSiteKey:       turnstileSiteKey,
		Newsletter:             newsletterClient,
		SecureCookies:          secureCookies,
		BaseURL:                baseURL,
		Mailer:                 mailer,
		EmailFrom:              fromAddr,
		StaffEmail:             staffEmail,
		MerchantTZ:             merchantTZ,
		ReminderScheduleNote:   reminderScheduleNote,
		UnsubscribeSigner:      unsubscribeSigner,
		OrderActionSigner:      orderActionSigner,
	}

	handler := web.NewRouter(deps)

	// HTTP server
	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8080"
	}

	// net/http's own errors (a repanicked handler, a malformed request line, a
	// TLS handshake failure) otherwise go through the stdlib logger as plain
	// text on stderr. Route them through the same JSON handler.
	//
	// WARN rather than ERROR: net/http has already handled these by closing the
	// connection, and most of them are scanners sending garbage. At ERROR every
	// one would become a Sentry event.
	httpErrorLog := slog.NewLogLogger(logger.Handler(), slog.LevelWarn)

	srv := &http.Server{
		Addr:           addr,
		Handler:        handler,
		ErrorLog:       httpErrorLog,
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20, // 1 MB
	}

	// Internal metrics server (localhost-only)
	metricsAddr := os.Getenv("METRICS_ADDR")
	if metricsAddr == "" {
		metricsAddr = "127.0.0.1:9090"
	}
	metricsSrv := &http.Server{
		Addr:         metricsAddr,
		Handler:      web.MetricsMux(metricsReg),
		ErrorLog:     httpErrorLog,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	}

	// Graceful shutdown
	errCh := make(chan error, 2)
	go func() {
		logger.Info("metrics server starting", "addr", metricsAddr)
		if err := metricsSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("metrics server: %w", err)
		}
	}()
	go func() {
		logger.Info("server starting", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("http server: %w", err)
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("server error: %w", err)
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	// Stop rate limit cleanup goroutine
	rateLimitStore.Stop()

	// Stop River gracefully
	if err := riverClient.Stop(shutdownCtx); err != nil {
		logger.Error("river stop", "error", err)
	}

	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		logger.Error("metrics server shutdown", "error", err)
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("server shutdown: %w", err)
	}

	logger.Info("server stopped")
	return nil
}

// base64DecodeKey decodes a base64-encoded AES-256 key (32 bytes).
func base64DecodeKey(encoded string) ([]byte, error) {
	if encoded == "" {
		return nil, fmt.Errorf("empty encryption key")
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("encryption key must be 32 bytes, got %d", len(key))
	}
	return key, nil
}

// logLevel reads LOG_LEVEL, defaulting to INFO. DEBUG is for local work and
// one-off production debugging; it is not the production default.
func logLevel() slog.Level {
	switch strings.ToUpper(strings.TrimSpace(os.Getenv("LOG_LEVEL"))) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// buildLogger assembles the slog logger. Always writes JSON to stdout; when
// Sentry is enabled, also forwards records to Sentry via the fanout handler.
func buildLogger(sentryEnabled bool) *slog.Logger {
	level := logLevel()
	jsonHandler := slog.NewJSONHandler(os.Stdout, logging.HandlerOptions(level))
	if !sentryEnabled {
		return slog.New(jsonHandler)
	}
	// Sentry stays at Info regardless of LOG_LEVEL: turning on debug logging
	// should not start shipping debug records to Sentry.
	return logging.NewWithHandlers(jsonHandler, hiresentry.NewSlogHandler(slog.LevelInfo))
}

// tenantIDFromEnv returns the tenant ID from TENANT_ID env var, or a fixed UUID for single-tenant.
func tenantIDFromEnv() uuid.UUID {
	if s := os.Getenv("TENANT_ID"); s != "" {
		id, err := uuid.Parse(s)
		if err == nil {
			return id
		}
	}
	// Single-tenant default — a deterministic UUID for this deployment
	return uuid.MustParse("00000000-0000-0000-0000-000000000001")
}

// parseWeekday resolves a weekday name (case-insensitive, e.g. "friday") for
// the ORDER_REMINDER_WEEKDAY override.
func parseWeekday(s string) (time.Weekday, error) {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(s, d.String()) {
			return d, nil
		}
	}
	return 0, fmt.Errorf("ORDER_REMINDER_WEEKDAY must be a weekday name, got %q", s)
}

// formatHour renders a 24-hour clock hour as a 12-hour label for staff-facing
// copy ("10am", "2pm").
func formatHour(h int) string {
	suffix := "am"
	display := h
	if h >= 12 {
		suffix = "pm"
	}
	if h > 12 {
		display = h - 12
	}
	if display == 0 {
		display = 12
	}
	return fmt.Sprintf("%d%s", display, suffix)
}

// dailyGrindVideoBaseURL normalises DAILY_GRIND_VIDEO_BASE_URL to end in one
// slash, so the page can append file names. Empty stays empty: the videos
// are off until their files are uploaded.
func dailyGrindVideoBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return strings.TrimRight(raw, "/") + "/"
}
