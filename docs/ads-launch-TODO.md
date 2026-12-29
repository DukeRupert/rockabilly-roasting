# Ads launch: the marketing team's page and SEO spec

Source: `Rockabilly Website Assets/` (received 2026-12-10). Three docs:
"Logan 1A - Page Changes, Before Launch", "1B Page Changes, After Launch",
and "Logan 2 - Technical SEO Steps", plus hero stills, hero video, the green-bean
film, share images and favicons. Cold ad spend starts only when everything in
the spec's gate passes (Logan 2, "Gate rule").

Gap survey of the code done 2026-12-10. It ran against a branch based on
34233993 (#94), so it missed #90 and #91; the items below are corrected
against origin/main at 3e330157. Recheck each item against current main
before starting it.

## Status, 2026-12-21

Items 1 to 9 shipped in **v1.143.0** (2026-12-11, PRs #111 to #122) and the
Our Story page in **v1.144.0** (#123). Boxes below were rechecked against
origin/main at 93490457 on 2026-12-21. What is left:

- **Ours, unblocked:** item 10 (warm-email rehearsal); /shipping "Your
  first Daily Grind order ships free." (see the WELCOME50 date below);
  the privacy page's "heads-up a few days before each Daily Grind
  delivery" line, true now, though the rest of that privacy change waits
  for item 9
- **Built 2026-12-21, branch `feat/offer-applied-lines`:** the promo
  strip's "Code X applied." line, "Have a code?" on /checkout, and "We
  email you a few days before each one" on the FAQ and the pay step
- **Waiting on Jerrod:** a /shipping meta description under 160 characters
- **Waiting on Kagen:** the referral reward rule (item 8; don't build it
  until he approves); his own words and full name for Our Story; the
  promise line, approved quotes, cold offer line, transit days
- **Waiting on funding:** which ad platforms run in January (probably Meta
  first), then the pixel ID and API token for the tags, the server-side
  events and the privacy page, which ship in one release
- **Dates:** GIFT20 ended 2026-12-21. WELCOME50 ends 2026-12-31 and the
  terms page says so; if it should run into the January ads, extend it in
  admin and change the terms wording in the same release

## Decided 2026-12-11

- **"Roasted to order" wins.** It replaces "roasted daily" (client-answers
  item 9) everywhere the spec says so
- Promo strip: staff text for visitors with no code; the spec's "Code X
  applied." line once the cookie holds a code
- `?code=` is accepted as an alias of `?promo=` on storefront GET routes only
- Video goes to R2, not the repo
- Passwordless sign-in: on hold, not to be built

## Already built that the spec doesn't account for

- `?promo=CODE` sets a 30-day `rr_promo` cookie and redirects to the clean URL
  (`internal/web/promo_code.go`). It is not `?code=` because the QuickBooks
  and Stripe callbacks already use `?code=`. Because of the cookie, the code
  doesn't need adding to internal links, and canonical URLs are already clean.
- Caps ($30 welcome and referral, $50 GIFT20), first-order-only discounts,
  "Also ships free", once-per-customer use, end-of-day expiry, GIFT20 limited
  to members, and the code box hidden once a code applies
- `?mode=subscribe` on product pages
- robots.txt AI groups carry the full Disallow list; no llms.txt; no FAQPage
- The checkout delivery choice (van, pickup, ship) exists; only its copy differs
- The free-shipping minimum is one setting ($50), read by checkout, the cart
  and /shipping

## Branches to land first

- [x] `feat/seo-titles`: merged as #91 (2026-12-04). Titles and
      descriptions for 18 pages, " | " brand suffix, slug-keyed product and
      help copy in `internal/ui/storefront/seo.go`. Still open from #91:
      the /catalog description ("Browse our collection of products"),
      Cascadia (organic and fair-trade claims; the Rev It Up "white coffee"
      title was approved 2026-12-29), the /wholesale description ("delivered on your schedule"), and
      "1 to 3 business days" in the /shipping description. Ten titles run
      over 70 characters
- [x] #90 (2026-12-04): trailing-slash 301 (SEO step 5), sitemap lastmod on
      every URL with no priority or changefreq (step 7). Step 6, the www
      redirect, is done in the server's Caddy config
- [x] PR #44 `feat/storefront-mobile-purchase-path`: landed inside #116
      (item 6), which replaced its buy bar with the spec's
- [x] `feat/seasonal-while-supplies-last`: merged as #126

## Conflicts with what the client already told us

- [x] **"Roasted to order" vs "Roasted daily."** Decided 2026-12-11:
      roasted to order. Revert item 9's "roasted daily" wording
- [x] **Phone number.** Decided 2026-12-11: #95 is right, 509-492-0668. The spec's 509-585-2320 is wrong; don't copy it
- [x] **"48 hours" vs "1 to 3 business days."** The spec bans "48 hours"
      (SEO step 18). Gone from the product trust line, the cart small print
      and the order confirmation page (item 1); `ad_launch_facts_test.go`
      keeps it out. The wholesale page's "48 hours for anything over 300 lb"
      is a lead time, not a ship time, and stays
- [ ] **"Fresh Weekly" / roast date.** The client said the roast date is
      stamped on every bag (item 10), so the home H2 is "Fresh isn't a
      slogan. It's a date." The "Fresh Weekly" stamp is gone (item 1); the
      H2 comes with the Phase 2 home rebuild
- [x] **Promo strip.** The spec wants fixed "Code X applied." lines tied to
      the visitor's code. Today staff write the banner text per discount and
      everyone eligible sees it. Plan (decided 2026-12-11): keep the staff
      text for visitors with no code, and show the spec's "applied" line once
      the cookie holds one. Built 2026-12-21: the line comes from the
      discount (amount, order kind, cap, end date), the cart's own code
      first, then the link's; only for a code checkout would take
- [x] **`?code=`.** The member email links `/catalog?code=GIFT20`, so
      `?code=` is an alias of `?promo=` on storefront GET routes only, never
      on the OAuth callback paths. Built in item 9

## Spec blanks the client has already answered (client-answers-2026-12)

| Spec blank | Answer |
|---|---|
| cap | $30 welcome and referral, $50 GIFT20 |
| first bag price | $9.00 on a 12oz (50% off $18); bigger bags hit the $30 cap |
| shipping rule | $6 flat, free at $50; first Daily Grind box ships free with the code |
| Alaska and Hawaii | We ship to all 50 states |
| towns | Kennewick, Pasco, Richland (production's ZIP list also covers Burbank and West Richland; still open) |
| days, cutoff | Mon/Thu runs, 9am cutoff (local delivery cutoff feature) |
| true hours | Mon to Thu 7a to 2p, Fri and Sat 8a to 4p (already in the footer and JSON-LD) |
| Rev It Up sizes | 1 lb ($18), 3 lb, 5 lb, espresso grind only |
| decaf process | Swiss Water (description still needs editing in admin) |
| roast date on bag | yes |
| wholesale minimum, lead time | 5 lb; a day's notice, 48 hours over 300 lb |

Still waiting: promise line, Kagen's own words and full name, approved
quotes, cold offer line, platforms funded in January, Content-Signal value,
transit days, welcome percent sign-off, referral rule sign-off.

## Phase 1: before ads (the gate)

### 1. Facts agree (small, mostly copy)
Branch `content/ads-launch-facts`. `ad_launch_facts_test.go` fails if a
banned phrase comes back.
- [x] "Roasted to order" back everywhere "roasted daily" went (home, catalog,
      product trust line, shipping, terms, subscriptions guide). The "Fresh
      Weekly" stamp on product and home images now says "Roasted to order"
- [x] One ship-time line: "1 to 3 business days" on the product trust line,
      cart small print and order confirmation. "let it rest" and "never more
      than a week old" are gone from home and /subscriptions
- [x] "Save 10%" (was "Save up to 10%"). Since item 6 the product page
      says the chosen cadence's own saving, never "up to"
- [x] Help guides: no "15%", "save you more" or "2 lb"; the spec's opening
      block and H1 for /help/subscriptions; "pause instead if you might come
      back"; /help/shopping replaced with the spec's text, except "Tap a
      category" for "Tap a roast chip" until the catalog rebuild adds chips
- [x] /shipping: "Roasted to order" section with the roast-date line; "What
      shipping costs" heading. The rate sentence stays built from the
      shipping settings, which is more exact than the spec's ("$50 or more",
      not "over $50"; all 50 states, not the lower 48)
- [x] /catalog description, minus "organic" and "white coffee", which are
      still held for Cascadia and Rev It Up (see #91)
- [x] Terms: WELCOME50 and GIFT20 end dates, "never had a Daily Grind
      subscription", "can't use your own referral code", subscription billing
      sentence. Referral wording waits for the rule change (item 8)
- [x] Sitemap lastmod moved for every page whose words changed
- [ ] /shipping "Your first Daily Grind order ships free." Only true while
      WELCOME50 and the referral offer have "Also ships free" in production.
      Confirmed in prod admin 2026-12-11; still to add, read from the
      discount so it goes away when WELCOME50 ends (2026-12-31)
- [ ] /shipping meta: the spec's version is 183 characters and puts back
      "1 to 3 business days", which Jerrod's Dec 3 trim dropped. Ask Jerrod
      for a trim under 160. Still the Dec 3 copy as of 2026-12-21
- [ ] **Privacy: moved to item 9.** Every change the spec asks for describes
      something not built yet: Meta, TikTok and Pinterest tags, the hashed
      email (Option B), and the first-bag and renewal heads-up emails.
      Publishing it now would make the page untrue. Ship it in the same
      release as the first tag or server-side event, before it goes on

### 2. Structured data and crawl hygiene (#112)
- [x] Organization block with `@id` on every page; CafeOrCoffeeShop on home
      and About only
- [x] Delete the unconditional $0 and $6 US shipping rates
- [x] Product: one Offer per size with SKU, category, roast and origin
- [x] `Vary: HX-Request` on every handler that branches on `IsHTMX`
- [x] /catalog description (was "Browse our collection of products")
- [x] og:image per page from `5 Share images/`, as an absolute URL
      (today it's relative, `/static/rockabilly-logo.png`); replace favicons
- [x] Product main image: alt sentence, width, height, fetchpriority

### 3. DECAF and ESPRESSO ONLY tags (#113)
- [x] Espresso-only, derived from brew-methods == ["espresso"] instead of
      a new attribute. Prod tags decaf `is-decaf` and seasonal
      `is-seasonal`; the storefront now reads those
- [x] One stamp component on catalog card, Daily Grind card, home, quiz
      result, lighter/darker cards, cart line and product page
- [x] Catalog card: real size (Rev It Up showed a hardcoded "12oz")

### 4. Quiz decaf fix (#114)
- [x] Q4 "How do you take your coffee?" with the decaf answer
- [x] Fifth result, The Sleeper, to Cascadia
- [x] Cruiser to Bike Blend by name; the `anyCard` fallback never picks decaf

### 5. The Daily Grind page (`/subscriptions`), the biggest item (#115)
- [x] Rebuild to the seven screens: hero still (WebP plus JPG, preloaded,
      fixed box), optional hero video layer with pause button, three starter
      cards, green-bean film, proof (hidden under two quotes), cost table,
      FAQ in HTML, "Five more" cards
- [x] Hide the promo strip on this page; offer line in the hero when a code
      applies
- [x] Video files go to R2, not the repo: the film is 15 to 19 MB per file
- [x] FAQ claims to check before publishing: "skip up to six" and the six
      cadences are read from the code and the live plans. "We email you a
      few days before" switched on 2026-12-21

### 6. Product page and the subscribe step
- [x] Buy bar (replaces PR #44's) with the spec's labels and price; no grind
      preselected; cadence as a dropdown, starting on the members' favourite;
      no quantity stepper; Daily Grind preselected from the /subscriptions
      cards (?mode=subscribe) or with a code
- [x] First-bag price on cards, the product choice and the buy bar when a
      code takes money off; "First bag ships free." for a free-shipping-only
      code
- [x] Per-coffee "one question" and the fixed lighter/darker order. Rev It
      Up's question went in when "white coffee" was approved, 2026-12-29
- [x] Subscribe pay step: "Have a code?" link, "Then $X plus shipping every
      [cadence], starting [date]", button "Start my Daily Grind". Held: wallet
      buttons first (are Apple/Google Pay live?) and the promise line. "We'll
      email you a few days before each one" switched on 2026-12-21
- [x] The same "Have a code?" rule on /checkout (2026-12-21)

### 7. Emails and confirmation
- [x] Renewal heads-up, three days before each renewal: a daily sweep at the
      notification send hour, one email per customer and renewal time,
      marked per renewal date (`subscriptions.heads_up_for`, migration 105).
      Skip / Swap / Pause are plain links to the account page. The "We'll
      email you a few days before each one" lines are on since 2026-12-21
- [x] First-delivery email: queued on delivery and five days after
      shipping, sent once (`orders.first_delivery_emailed_at`); signup
      orders only; the brew line comes from the coffee's brew methods
- [x] Confirmation page: "You're in.", next steps, referral block with
      "Copy my link", source chips (`orders.heard_about`, migration 104).
      The subscribe flow now lands on it too. Email, chips and link show
      only to the browser that paid (a signed day-long cookie). The reward
      line says "a free bag when they join" until item 8 changes the rule
- [x] Referral block in the confirmation email, plus the spec's retail
      wording, subject "You're in. Order N" and next-bag line; wholesale
      keeps its old wording. All three emails sign off "Kagen" (decided
      2026-12-11)

### 8. Referral rule
- [ ] Reward after the friend's **second** paid delivery, not the first
      capture; one per shipping address
- [x] "Copy my link" beside "Copy code" on the account card; the linked
      page greets with the member's first name (built in item 5)

### 9. Tracking
- [x] Purchase value = subtotal after discount, no tax or shipping, for GA4
      and the Google Ads conversion alike; `order_type` (subscription or
      one_time) on purchase. The privacy page now says what Ads gets
- [x] begin_checkout from the product page to /subscribe (member price);
      `offer_applied` with source `link` (a five-minute readable
      `rr_offer_link` cookie the page sends once) or `typed` (both Svelte
      checkouts, on the server's acceptance); `?code=` is an alias of
      `?promo=` on storefront GETs. Since 2026-12-21 the `link` cookie is set
      only when the offer strip would show the code as applied for that
      shopper and cart, so a made-up or ended code sends nothing
- [x] page_view on boosted navigation carried the previous page's title
      (htmx pushes the address before the swap); it now goes after settle.
      The first page_view of a load had no title at all (the script runs
      above <title>); it now waits for DOMContentLoaded
- [x] Boosted navigation never changed the document title: the partials
      had no <title>, so the tab and every later page_view named the first
      page. A boosted GET into #main-content is now answered as a page
      (`boostedPages`, IsHTMX false) and the Storefront layout renders just
      <title> plus the content; a redirect from one becomes HX-Redirect
- [ ] The platforms' subscribe event: with the Meta/TikTok/Pinterest tags
- [ ] Meta, TikTok, Pinterest tags, only for funded platforms
- [ ] Server-side purchase and subscribe with hashed email and a shared
      event id (Option B). Biggest tracking item; needs per-platform API keys

### 10. Warm-email rehearsal (SEO step 51)
- [ ] Fresh-visitor link check with curl (a signed-in browser hides what a
      stranger sees): every link the warm emails carry, with and without
      `?code=`, lands where it should and shows the right offer
- [ ] A checklist for UC to run the same rehearsal from their side

## Phase 2: after launch

Header menu and cart icon; footer additions; home rebuild; catalog rebuild
(no search, roast chips, 2 per row, fixed order, "Not sure?"); About rewrite
(shipped 2026-12-11 without Kagen's own words, which still wait); wholesale Questions; help index, checkout and
account pages; cart rest ("Make it a Daily Grind" link, auto-update quantity);
404 copy; self-host fonts and pin Alpine; GA4 extras; Merchant Center feed;
the two collection pages only if the keyword check supports them.

**Sign-in.** The spec describes passwordless sign-in ("No password"). Today
login takes a password or a magic link. On hold (2026-12-11): don't build it.
