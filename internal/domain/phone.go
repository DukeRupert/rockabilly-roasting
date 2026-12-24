package domain

import (
	"regexp"
	"strings"
)

// phoneExtension splits a trailing extension ("x12", "ext. 12", "#12") off a
// phone number.
var phoneExtension = regexp.MustCompile(`(?i)^(.*\d.*?)[\s,;]*(?:#|x|ext\.?|extension)[\s:.]*(\d{1,6})\s*$`)

// DialNumber turns a phone number as a customer typed it into the form a tel:
// link needs: "(509) 555-0142 x12" becomes "+15095550142,12", where the comma
// is the pause before the extension is dialed.
//
// Phone fields are free text, so not everything in one can be dialed. It
// returns "" rather than guess (two numbers in one field, letters, a digit
// missing), and callers show plain text instead: a link that rings a stranger
// is worse than no link.
func DialNumber(phone string) string {
	phone = strings.TrimSpace(phone)
	ext := ""
	if m := phoneExtension.FindStringSubmatch(phone); m != nil {
		phone, ext = m[1], ","+m[2]
	}

	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, phone)

	if strings.HasPrefix(phone, "+") && !strings.HasPrefix(digits, "1") {
		// International, already carrying its country code. E.164 allows 15.
		if len(digits) < 8 || len(digits) > 15 {
			return ""
		}
		return "+" + digits + ext
	}

	// Everything else is read as a US or Canadian number, whose area code
	// never starts with 0 or 1.
	if len(digits) == 11 && digits[0] == '1' {
		digits = digits[1:]
	}
	if len(digits) != 10 || digits[0] < '2' {
		return ""
	}
	return "+1" + digits + ext
}
