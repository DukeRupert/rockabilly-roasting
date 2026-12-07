package storefront

// Holiday 2026 accents. Remove this file, the giftPick sticker in
// productCardPaper and the garland dividers on the home page after New Year's.

// giftPickSlugs are the roasts wearing the "Gift pick" sticker this season.
// Keep it to two or three so the sticker still means something.
var giftPickSlugs = map[string]bool{
	"2-stroke": true,
	"chop-top": true,
}

// isGiftPick reports whether a product card gets the "Gift pick" sticker.
func isGiftPick(slug string) bool {
	return giftPickSlugs[slug]
}
