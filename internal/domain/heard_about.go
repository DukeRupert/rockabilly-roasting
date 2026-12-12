package domain

// HeardAbout is a buyer's answer to "Where did you hear about us?" on the
// order confirmation page. The values match the orders_heard_about_check
// constraint (migration 104).
type HeardAbout string

const (
	HeardAboutInstagramFacebook HeardAbout = "instagram_facebook"
	HeardAboutTikTok            HeardAbout = "tiktok"
	HeardAboutYouTube           HeardAbout = "youtube"
	HeardAboutTVStreaming       HeardAbout = "tv_streaming"
	HeardAboutPinterest         HeardAbout = "pinterest"
	HeardAboutGoogle            HeardAbout = "google"
	HeardAboutFriend            HeardAbout = "friend"
	HeardAboutCafe              HeardAbout = "cafe"
	HeardAboutOther             HeardAbout = "other"
)

// HeardAboutOption is one chip: the stored value and the words on it.
type HeardAboutOption struct {
	Value HeardAbout
	Label string
}

// HeardAboutOptions are the chips in the spec's order.
var HeardAboutOptions = []HeardAboutOption{
	{HeardAboutInstagramFacebook, "Instagram or Facebook"},
	{HeardAboutTikTok, "TikTok"},
	{HeardAboutYouTube, "YouTube"},
	{HeardAboutTVStreaming, "TV or streaming"},
	{HeardAboutPinterest, "Pinterest"},
	{HeardAboutGoogle, "Google search"},
	{HeardAboutFriend, "A friend"},
	{HeardAboutCafe, "The cafe"},
	{HeardAboutOther, "Other"},
}

// Label is the chip's words, "" for a value not on the list.
func (h HeardAbout) Label() string {
	for _, o := range HeardAboutOptions {
		if o.Value == h {
			return o.Label
		}
	}
	return ""
}
