package storefront

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// "Our Story" is the 1B page changes doc's page, shipped without the lines
// that wait on Kagen. Before it, /about was a short hero, a "story's coming
// soon" line and a contact form that filled a phone screen: people took the
// Story link for a contact page.
func TestAboutIsTheStoryPage(t *testing.T) {
	html := renderTo(t, AboutContent(AboutProps{}))

	for _, want := range []string{
		"Small batch,", "swagger.",
		"We're a coffee roaster and cafe on West Kennewick Ave.",
		"We've been at it since 2014.",
		"How we roast.", "We listen for the crack.",
		"Who it&#39;s for.", "Serious coffee for seriously unserious people.",
		"The short version.", "We roast eight coffees to order",
		"and ship to all 50 states.",
		`href="/catalog"`, "Shop the coffee",
		"Come see us.", "509-492-0668", "7am – 2pm", "8am – 4pm",
		"Send message", `href="/wholesale"`,
		"Say hello.", "Questions or feedback? We read it and we write back.",
	} {
		assert.Contains(t, html, want)
	}
	// The story comes before the contact form, which is last.
	assert.Less(t, strings.Index(html, "How we roast."), strings.Index(html, "Come see us."))

	for _, never := range []string{
		"story's coming here soon",
		"How we got here.", // waits for Kagen's own words
		"[WAITING",
		"509-585-2320", // the spec's number; #95 is right
		"wholesale inquiries",
	} {
		assert.NotContains(t, html, never)
	}
}

// The hero is Kagen at the roaster: a phone photo and a desktop one, with
// real alt text.
func TestAboutHeroIsKagenAtTheRoaster(t *testing.T) {
	html := renderTo(t, AboutContent(AboutProps{}))
	assert.Contains(t, html, `srcset="/static/about/about-hero-kagen-roaster-desktop-2400x1200.webp"`)
	assert.Contains(t, html, `srcset="/static/about/about-hero-kagen-roaster-phone-1170x1600.webp"`)
	assert.Contains(t, html, `alt="Kagen at the drum roaster in the Kennewick shop"`)
	assert.Contains(t, html, `id="about-h1"`)
}

// "Deliver locally around the Tri-Cities" is said only while checkout
// offers local delivery.
func TestAboutDeliveryClauseFollowsTheSetting(t *testing.T) {
	assert.Contains(t, renderTo(t, AboutContent(AboutProps{LocalDelivery: true})), "deliver locally around the Tri-Cities,")
	assert.NotContains(t, renderTo(t, AboutContent(AboutProps{})), "deliver locally")
}

// The full page preloads only the hero photo each breakpoint shows.
func TestAboutPagePreloadsTheHero(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, AboutPage(AboutProps{}).Render(context.Background(), &buf))
	html := buf.String()
	assert.Contains(t, html, `href="/static/about/about-hero-kagen-roaster-phone-1170x1600.webp"`)
	assert.Contains(t, html, `media="(max-width: 767px)"`)
	assert.Contains(t, html, `href="/static/about/about-hero-kagen-roaster-desktop-2400x1200.webp"`)
}

// The contact form is at the bottom of a long page. It must post as a page,
// not through hx-boost: a boosted POST drops the redirect's #contact and its
// swap scrolls to the top, so neither "Message sent!" nor an error is seen.
func TestAboutContactFormPostsAsAPage(t *testing.T) {
	html := renderTo(t, AboutContent(AboutProps{}))
	assert.Contains(t, html, `<form method="POST" action="/about/contact" hx-boost="false"`)
	assert.Contains(t, renderTo(t, AboutContent(AboutProps{ContactSuccess: true})), `role="status"`)
	html = renderTo(t, AboutContent(AboutProps{ContactError: "Please fill in all fields."}))
	assert.Contains(t, html, `role="alert"`)
	assert.Contains(t, html, `x-init="$el.scrollIntoView({ block: 'center' })"`)
}

// Links that promise the cafe or a way to write to us land on the visit
// section, as pages (a boosted swap would scroll back to the top).
func TestCafeAndContactLinksLandOnTheVisitSection(t *testing.T) {
	var home bytes.Buffer
	require.NoError(t, HomeContent(HomePageProps{}).Render(context.Background(), &home))
	assert.Equal(t, 2, strings.Count(home.String(), `href="/about#contact" hx-boost="false"`))
	var help bytes.Buffer
	require.NoError(t, HelpIndexContent(HelpIndexProps{}).Render(context.Background(), &help))
	assert.Contains(t, help.String(), `href="/about#contact" hx-boost="false"`)
}
