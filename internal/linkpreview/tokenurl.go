package linkpreview

// CANT-387 (SERV-338 plan rev 1, ruling 3 → option 1): the token rule. A preview
// is fetched while the member is still composing, so a pasted magic sign-in
// link, password reset, unsubscribe link or signed URL would be opened by this
// server even if the message is never sent, and a link that does not resist
// prefetch is consumed by that GET. A URL that looks single-use is therefore no
// card, decided from the URL alone, BEFORE ANY SOCKET OPENS: the existing
// ClassEmpty error with detail token_url, so the endpoint answers its uniform
// 204 and writes nothing to uploads.
//
// It applies to every URL a PAGE fetch would request: the pasted URL (checked
// by the endpoint before its limiter and cache, and again by Guarded.Preview)
// and each redirect hop of the page fetch (checkRedirect, which runs before
// net/http sends the hop), so a shortener that redirects to a reset link costs
// the shortener's request and never the reset link's. It does NOT apply to the
// og:image URL or its redirects (the page fetch's context marks which is which):
// a signed CDN image (X-Amz-Signature, sig=) is the common case for a real
// card's picture, and an image GET does not sign anybody in or out.
//
// The accepted cost, stated by the ruling: some legitimate links lose their
// card (a page whose query happens to carry code=). The lists are owned by the
// CANT project, in code, with no configuration override. An entry is added, or
// a false positive answered, with a row in TestTokenURL first, as wall.go's are.

import (
	"net/url"
	"strings"
)

// detailTokenURL is the ClassEmpty detail for a URL the token rule refuses. It
// is what the endpoint logs as detail=, and never contains the URL.
const detailTokenURL = "token_url"

// tokenQueryKeys are the folded query keys that make a URL single-use. A key
// matches when it EQUALS one of these after lowercasing, never when it merely
// contains one, so ?keyword=, ?codec= and ?authors= keep their card.
//
// The first eight are the ruling's. The rest are the same rule's siblings: the
// other halves of an S3 or GCS presigned URL (a credential or session token is
// as much the grant as the signature), and Google's signature parameter.
var tokenQueryKeys = map[string]bool{
	"token":     true,
	"code":      true,
	"key":       true,
	"sig":       true,
	"signature": true,
	"auth":      true,
	"otp":       true,

	"x-amz-signature":      true,
	"x-amz-credential":     true,
	"x-amz-security-token": true,
	"x-goog-signature":     true,
	"x-goog-credential":    true,
}

// tokenQuerySuffixes widen tokenQueryKeys to the compound forms of the same
// credential: access_token, refresh_token, id_token, reset_token, auth-token.
// Only a separator before "token" counts, so pagetoken (pageToken, folded) is
// not matched, and neither is tokens or tokenizer.
var tokenQuerySuffixes = []string{"_token", "-token"}

// tokenPathMarkers are the path segments that make a URL single-use. A marker
// matches a WHOLE SEGMENT at any depth, or a segment that begins with it and
// continues after a "-", "_" or "." (tokenSegmentHas): /reset, /password/reset,
// /reset-password, /verify-email, /verify.php and /unsubscribe_confirm match;
// /verified-reviews, /resets, /magician and /the-great-reset do not.
var tokenPathMarkers = []string{
	"reset",
	"magic",
	"verify",
	"unsubscribe",
}

// tokenURL reports whether a page URL looks single-use under the rule above.
// u is a parsed URL; its query is read decoded (url.Query), so a key spelled
// %74oken is still token, and its path is u.Path, also decoded. The fragment is
// not read: it never leaves the client, so it is not what a fetch would send.
func tokenURL(u *url.URL) bool {
	for k := range u.Query() {
		k = strings.ToLower(k)
		if tokenQueryKeys[k] {
			return true
		}
		for _, s := range tokenQuerySuffixes {
			if strings.HasSuffix(k, s) && len(k) > len(s) {
				return true
			}
		}
	}
	for _, seg := range strings.Split(strings.ToLower(u.Path), "/") {
		if tokenSegmentHas(seg) {
			return true
		}
	}
	return false
}

// tokenSegmentHas reports whether one lowercased path segment is a marker, or a
// marker followed by "-", "_" or ".".
func tokenSegmentHas(seg string) bool {
	for _, m := range tokenPathMarkers {
		rest, ok := strings.CutPrefix(seg, m)
		if ok && (rest == "" || rest[0] == '-' || rest[0] == '_' || rest[0] == '.') {
			return true
		}
	}
	return false
}

// TokenURL is the endpoint's check on the canonical URL it is about to look up
// and fetch (Canonical's output), so a token URL spends no limiter token, is
// never a cache key and opens no socket. It returns the ClassEmpty error the
// endpoint logs, or nil. A URL that does not parse is not this rule's question
// (Canonical has already answered it) and is nil here.
func TokenURL(canonical string) error {
	u, err := url.Parse(canonical)
	if err != nil || !tokenURL(u) {
		return nil
	}
	return newErr(ClassEmpty, detailTokenURL, nil)
}
