# Client answers, 2026-12-01

The client's answers to the 18 questions on offers, shipping, coffee facts and
the shop. Numbering follows theirs (there is no 8).

## Done in code
- [x] 9. "Roasted daily" replaces "roasted to order" on the product page, the
      catalog, the home page, the terms, the shipping page and the storefront
      subscriptions guide
- [x] 10. The shipping page and the subscriptions guide say the roast date is
      stamped on every bag
- [x] 6. Shipping page: "We ship to all 50 states, Alaska and Hawaii included."
- [x] 7. Shipping page names Kennewick, Pasco and Richland, inside city
      limits, only while local delivery is switched on
- [x] 13. "Small batch" and "specialty grade" were already on the home and
      about pages (the wholesale page says "small-batch specialty"). No change.
      (2026-12-11: the Our Story rewrite dropped "specialty grade" from About.)
- [x] 14. Footer Friday now 8a to 4p; JSON-LD opening hours match. The home
      page's hours strip said "6am – 2pm · Mon – Thu" and now gives the
      client's full hours
- [x] 18. Wholesale page: 5 lb minimum, a day's notice, 48 hours over 300 lb

## Needs code (features)
- [x] 1. Free shipping on a new member's first box, one time, tied to the
      code or link: an "Also ships free" discount setting, on branch
      `feat/discount-cap-free-shipping`
- [x] 2. Caps: WELCOME50 and referrals at most $30 off, GIFT20 at most $50
      off: a "Most off per order" setting, on the same branch
- [ ] After deploy, in admin: WELCOME50 and the referral offer get a $30 cap
      and "Also ships free"; GIFT20 gets a $50 cap
- [ ] 18. The 5 lb wholesale minimum is shown on the page but not enforced.
      The portal only checks per-variant minimums

## Production data (checked read-only 2026-12-01)
- [x] 3. The 12oz bags are $18.00 for most coffees (Rev It Up's $18 bag is
      the 1 lb). The percentage comes off the subtotal before shipping, so one
      bag gives $9.00. A bigger box gets more off until the cap (item 2) lands
- [x] 9. No "roasted to order" or "don't roast until you order" wording in
      product descriptions, announcements or discount banners
- [x] 15/16. No first person in product descriptions
- [x] 14. Pickup instructions are blank, so no old hours there (and no hours
      at all in the pickup emails)
- [x] 11. Rev It Up's live variants are all espresso grind (1 lb $18, 3 lb,
      5 lb); every whole-bean and other grind is archived. Ground only holds
- [ ] 11. Rev It Up description calls it a "Brazilian blonde roast" and never
      says white coffee. Edit in admin once wording is agreed
- [ ] 12. Cascadia description says fair trade, organic and "100% chemical-free
      processing" but doesn't name Swiss Water. Edit in admin
- [ ] WELCOME50's site banner still reads "Black Friday: 50% off your first
      Daily Grind box with code WELCOME50"
- [ ] 7. Local delivery is decided by ZIP code. Production's list
      (2026-12-02) also covers Burbank (99323) and West Richland (99353),
      which the client's answer leaves out, and ZIP codes don't follow city
      limits. Ask whether to drop those two from the admin shipping settings

## Waiting on the client
- [ ] 4. January offer: decide in January
- [ ] 5. 14-day promise, one per customer, with "One swap per customer." as
      fine print. No copy for it exists on the site yet: need the wording and
      where it goes
- [ ] 7. Van delivery days and cutoff
- [ ] 15 and 16. About page rewrite. Shipped 2026-12-11 as the 1B doc's
      "Our Story", without the lines that wait on Kagen: the "How we got
      here." heading with his own words, and "by NAME". Those go in once he
      sends them. Rule for all
      copy: "we", never "I" or "my". Storefront and email copy checked: only
      customer-voice labels such as "My account" and "Remember me" use first
      person, which is fine
- [ ] 17. "Some members for ten years" approved, with no member count. Pick a
      spot for it (About rewrite or the subscriptions page)
