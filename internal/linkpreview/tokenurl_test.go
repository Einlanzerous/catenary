package linkpreview

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// CANT-387. TestTokenURL is the rule's fixture table: one row per query key and
// path marker the ruling names, the siblings the builder added, and the near
// misses that must stay cards. An entry is added to tokenurl.go only with a row
// here first. NOTHING HERE TOUCHES THE INTERNET: the Guarded tests serve every
// name from one loopback httptest server.
func TestTokenURL(t *testing.T) {
	cases := []struct {
		url   string
		token bool
	}{
		// The ruling's query keys, one row each.
		{"https://example.com/login?token=abc", true},
		{"https://example.com/cb?code=abc", true},
		{"https://maps.example.com/api?key=abc", true},
		{"https://cdn.example.com/file?sig=abc", true},
		{"https://cdn.example.com/file?signature=abc", true},
		{"https://example.com/enter?auth=abc", true},
		{"https://example.com/enter?otp=123456", true},
		{"https://bucket.s3.amazonaws.com/a.pdf?X-Amz-Signature=abc", true},

		// The ruling's path markers, one row each.
		{"https://example.com/reset", true},
		{"https://example.com/magic", true},
		{"https://example.com/verify", true},
		{"https://example.com/unsubscribe", true},

		// Siblings the same rule covers.
		{"https://bucket.s3.amazonaws.com/a.pdf?X-Amz-Credential=abc", true},
		{"https://bucket.s3.amazonaws.com/a.pdf?X-Amz-Security-Token=abc", true},
		{"https://storage.googleapis.com/b/o?X-Goog-Signature=abc", true},
		{"https://storage.googleapis.com/b/o?X-Goog-Credential=abc", true},
		{"https://example.com/cb?access_token=abc", true},
		{"https://example.com/cb?refresh_token=abc", true},
		{"https://example.com/cb?id_token=abc", true},
		{"https://example.com/cb?reset-token=abc", true},

		// Matching rules: case, decoding, position.
		{"https://example.com/x?TOKEN=abc", true},
		{"https://example.com/x?Code=abc", true},
		{"https://example.com/x?%74oken=abc", true},
		{"https://example.com/x?a=1&token=", true},
		{"https://example.com/RESET", true},
		{"https://example.com/account/password/reset", true},
		{"https://example.com/users/verify/abc123", true},
		{"https://example.com/reset-password", true},
		{"https://example.com/reset_password", true},
		{"https://example.com/verify-email", true},
		{"https://example.com/verify.php", true},
		{"https://example.com/auth/magic/abc", true},
		{"https://example.com/unsubscribe_confirm?u=1", true},
		{"https://example.com/%72eset", true},

		// Near misses: these keep their card.
		{"https://www.youtube.com/watch?v=x-wqMcYMNdg", false},
		{"https://youtu.be/x-wqMcYMNdg?si=abc&t=42", false},
		{"https://www.example.com/search?q=token", false},
		{"https://www.example.com/reviews/verified-reviews", false},
		{"https://example.com/resets", false},
		{"https://example.com/magician", false},
		{"https://example.com/2026/11/the-great-reset", false},
		{"https://example.com/unsubscribed-readers-speak", false},
		{"https://example.com/x?keyword=abc", false},
		{"https://example.com/x?codec=h264", false},
		{"https://example.com/x?authors=ada", false},
		{"https://example.com/x?tokens=3", false},
		{"https://example.com/x?pageToken=abc", false},
		{"https://example.com/x?_token", false},
		{"https://example.com/blog/how-to-reset-your-router", false},
		{"https://example.com/x#token=abc", false},
		{"https://example.com/", false},
	}
	for _, c := range cases {
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatalf("%s: %v", c.url, err)
		}
		if got := tokenURL(u); got != c.token {
			t.Errorf("tokenURL(%s) = %v, want %v", c.url, got, c.token)
		}
		err = TokenURL(c.url)
		if c.token && (ClassOf(err) != ClassEmpty || DetailOf(err) != detailTokenURL) {
			t.Errorf("TokenURL(%s) = %v, want empty (token_url)", c.url, err)
		}
		if !c.token && err != nil {
			t.Errorf("TokenURL(%s) = %v, want nil", c.url, err)
		}
	}
}

// TestTokenURLErrorNeverCarriesTheURL: the error is what the endpoint logs.
func TestTokenURLErrorNeverCarriesTheURL(t *testing.T) {
	err := TokenURL("https://example.com/reset?token=s3cr3t")
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "reset") {
		t.Errorf("error text %q carries the URL", err)
	}
}

// TestGuardedTokenURLOpensNoSocket runs the real Guarded: a pasted token URL is
// refused before any lookup or request, and a shortener that redirects to a
// reset link costs the shortener's request and never the reset link's.
func TestGuardedTokenURLOpensNoSocket(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	_, base := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Host+r.URL.Path)
		mu.Unlock()
		port := portOf(r.Host)
		switch {
		case strings.HasPrefix(r.Host, "short.example:"):
			http.Redirect(w, r, "http://accounts.example:"+port+"/password/reset?u=1", http.StatusFound)
		case strings.HasPrefix(r.Host, "signed.example:"):
			http.Redirect(w, r, "http://files.example:"+port+"/a.pdf?X-Amz-Signature=abc", http.StatusFound)
		case strings.HasPrefix(r.Host, "cdn.example:") && r.URL.Path == "/thumb":
			// An og:image that redirects to a presigned URL: an ordinary picture.
			http.Redirect(w, r, "http://cdn.example:"+port+"/thumb.png?X-Amz-Signature=abc", http.StatusFound)
		case strings.HasPrefix(r.Host, "cdn.example:") && r.URL.Path == "/thumb.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(tinyPNG)
		case strings.HasPrefix(r.Host, "pictured.example:"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<head><title>A page with a signed picture</title><meta property="og:image" content="http://cdn.example:`+port+`/thumb"></head>`)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<head><title>A page that must not be opened</title></head>`)
		}
	}))
	port := portOf(strings.TrimPrefix(base, "http://"))
	loop := [][]string{{"127.0.0.1"}}
	env, l := testEnv([]string{"127.0.0.1"}, map[string][][]string{
		"accounts.example": loop, "short.example": loop,
		"signed.example": loop, "files.example": loop,
		"pictured.example": loop, "cdn.example": loop,
	})
	g := newGuarded(testConfig(), env)
	requested := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...)
	}

	// Pasted: no lookup, no request.
	for _, raw := range []string{
		"http://accounts.example:" + port + "/reset-password?u=1",
		"http://accounts.example:" + port + "/welcome?token=abc",
	} {
		p, err := g.Preview(context.Background(), raw)
		if ClassOf(err) != ClassEmpty || DetailOf(err) != detailTokenURL {
			t.Fatalf("pasted token URL: p = %+v, err = %v; want empty (token_url)", p, err)
		}
	}
	if got := requested(); len(got) != 0 {
		t.Errorf("a pasted token URL was requested: %v", got)
	}
	if n := l.count["accounts.example"]; n != 0 {
		t.Errorf("a pasted token URL was resolved %d times; want 0", n)
	}

	// A hop: the shortener is opened, the reset link never is.
	for _, c := range []struct{ host, never string }{
		{"short.example", "accounts.example:" + port + "/password/reset"},
		{"signed.example", "files.example:" + port + "/a.pdf"},
	} {
		p, err := g.Preview(context.Background(), "http://"+c.host+":"+port+"/x")
		if ClassOf(err) != ClassEmpty || DetailOf(err) != detailTokenURL {
			t.Fatalf("%s: p = %+v, err = %v; want empty (token_url)", c.host, p, err)
		}
		got := requested()
		if len(got) == 0 || got[len(got)-1] != c.host+":"+port+"/x" {
			t.Errorf("%s: requests = %v; want the shortener's request last", c.host, got)
		}
		for _, r := range got {
			if r == c.never {
				t.Errorf("%s: the token hop %s was requested", c.host, c.never)
			}
		}
	}

	// The image fetch is exempt: an og:image that redirects to a presigned URL
	// keeps its picture.
	p, err := g.Preview(context.Background(), "http://pictured.example:"+port+"/post")
	if err != nil || len(p.Image) == 0 {
		t.Errorf("signed og:image redirect: p = %+v, err = %v; want a card with its picture", p, err)
	}

	// A near miss on the same harness is still a card.
	p, err = g.Preview(context.Background(), "http://accounts.example:"+port+"/reviews/verified-reviews")
	if err != nil || p.Title == "" {
		t.Errorf("near miss: p = %+v, err = %v; want a card", p, err)
	}
}
