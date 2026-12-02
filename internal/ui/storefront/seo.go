package storefront

// Search titles and descriptions for pages whose copy lives in the database
// or in help Markdown, where the visible heading is not what search should
// show. Copy comes word for word from Jerrod's page changes docs ("Logan 1A"
// and "1B"); change it there first.
//
// An empty Description keeps the page's current one. That is deliberate for
// pages whose new description is waiting on approval (over 160 characters,
// or a claim Kagen has not confirmed). Rev It Up and Cascadia are absent for
// the same reason: their new titles carry unconfirmed claims.
//
// A description over 160 characters fails TestSEODescriptionsFitSnippet.

type pageSEO struct {
	Title       string
	Description string
}

var productSEO = map[string]pageSEO{
	"cloud-9": {
		Title:       "Cloud 9 Medium Roast Coffee, Dark Chocolate and Berry | Rockabilly Roasting Co.",
		Description: "Cloud 9 blends Ethiopia, Guatemala and Sumatra, each roasted on its own. Dark chocolate, brown sugar, berry and sweet orange. Roasted to order in Kennewick, WA.",
	},
	"ethiopia": {
		Title:       "Ethiopia Light Roast Coffee, Single Origin | Rockabilly Roasting Co.",
		Description: "Single origin Ethiopia, roasted light: lemon citrus, berry and floral notes with a clean, dry finish. Roasted to order in Kennewick, WA. Whole bean or ground.",
	},
	// Title only: the new descriptions are over 160 characters and with
	// Jerrod for trimming.
	"chop-top":   {Title: "Chop Top Dark Roast Coffee, Roasted to Order | Rockabilly Roasting Co."},
	"2-stroke":   {Title: "2-Stroke Medium-Dark Roast Coffee and Espresso | Rockabilly Roasting Co."},
	"bike-blend": {Title: "Bike Blend Medium Roast Coffee, Smooth and Fruity | Rockabilly Roasting Co."},
	"guatemala":  {Title: "Guatemala Medium-Dark Roast Coffee, Single Origin | Rockabilly Roasting Co."},
}

var helpArticleSEO = map[string]pageSEO{
	"shopping": {
		Title:       "Shopping Guide | Help | Rockabilly Roasting Co.",
		Description: "How to browse coffees, choose a size and grind, and use your cart at Rockabilly Roasting Co.",
	},
	"checkout": {
		Title:       "Checkout Guide | Help | Rockabilly Roasting Co.",
		Description: "How checkout works at Rockabilly Roasting Co.: guest checkout, free local delivery and pickup, promo codes and payment.",
	},
	"subscriptions": {
		Title:       "The Daily Grind: How the Subscription Works | Help | Rockabilly Roasting Co.",
		Description: "How to start, change, skip, pause or cancel The Daily Grind coffee subscription from Rockabilly Roasting Co.",
	},
	"account": {
		Title:       "Your Account | Help | Rockabilly Roasting Co.",
		Description: "How to sign in with an emailed link, see your orders, manage The Daily Grind and update addresses.",
	},
}

// productPageTitle is the search title for a product page.
func productPageTitle(slug, fallback string) string {
	if s, ok := productSEO[slug]; ok && s.Title != "" {
		return s.Title
	}
	return fallback
}

// productPageDescription is the meta description for a product page.
func productPageDescription(slug, fallback string) string {
	if s, ok := productSEO[slug]; ok && s.Description != "" {
		return s.Description
	}
	return fallback
}

// helpArticleTitle is the search title for a help article. The fallback
// uses a colon, never a double hyphen.
func helpArticleTitle(slug, articleTitle string) string {
	if s, ok := helpArticleSEO[slug]; ok && s.Title != "" {
		return s.Title
	}
	return articleTitle + ": Help"
}

// helpArticleDescription is the meta description for a help article.
func helpArticleDescription(slug, articleTitle string) string {
	if s, ok := helpArticleSEO[slug]; ok && s.Description != "" {
		return s.Description
	}
	return "Help: " + articleTitle
}
