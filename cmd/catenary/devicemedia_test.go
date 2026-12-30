package main

// CANT-463: GET /device-media/{key}, through setup() and the real store — a
// live bearer first, then exactly what GET /media serves.

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/magos/catenary/internal/store"
)

// deviceMedia is the app's rewrite of a served /media/ URL.
func deviceMedia(t *testing.T, u string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(u, "/media/")
	if !ok {
		t.Fatalf("url = %q; want a /media/ URL", u)
	}
	return "/device-media/" + rest
}

func (r *uploadRig) fetch(method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.d.router.ServeHTTP(rec, req)
	return rec
}

func TestDeviceMediaServesALiveBearerWhatMediaServes(t *testing.T) {
	r := newUploadRig(t)
	main, thumb := pngBytes(t, 200), pngBytes(t, 90)
	u, _ := r.sendImage(main, thumb)
	du := deviceMedia(t, u)
	auth := "Bearer " + r.token

	for name, c := range map[string]struct {
		method, query, rng string
		want               int
	}{
		"full":  {http.MethodGet, "", "", http.StatusOK},
		"thumb": {http.MethodGet, "&v=thumb", "", http.StatusOK},
		"range": {http.MethodGet, "", "bytes=2-5", http.StatusPartialContent},
		"head":  {http.MethodHead, "", "", http.StatusOK},
		"bad v": {http.MethodGet, "&v=full", "", http.StatusBadRequest},
	} {
		hdr := map[string]string{}
		if c.rng != "" {
			hdr["Range"] = c.rng
		}
		// The web's door is unchanged: no bearer, same answer as before.
		open := r.fetch(c.method, u+c.query, hdr)
		hdr["Authorization"] = auth
		signedIn := r.fetch(c.method, du+c.query, hdr)

		if open.Code != c.want || signedIn.Code != c.want {
			t.Errorf("%s: /media = %d, /device-media = %d; want %d", name, open.Code, signedIn.Code, c.want)
		}
		if !bytes.Equal(open.Body.Bytes(), signedIn.Body.Bytes()) {
			t.Errorf("%s: the two routes served different bytes", name)
		}
		if !reflect.DeepEqual(open.Header(), signedIn.Header()) {
			t.Errorf("%s: headers differ: /media %v, /device-media %v", name, open.Header(), signedIn.Header())
		}
	}
}

func TestDeviceMediaRefusesEveryCallerWithoutALiveBearer(t *testing.T) {
	r := newUploadRig(t)
	u, _ := r.sendImage(pngBytes(t, 61), nil)
	du := deviceMedia(t, u)
	auth := "Bearer " + r.token
	// Well signed up to the last character, which is not.
	badSig := du[:len(du)-1] + "!"

	refused := func(name, method, target, authorization string) {
		t.Helper()
		hdr := map[string]string{}
		if authorization != "" {
			hdr["Authorization"] = authorization
		}
		rec := r.fetch(method, target, hdr)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d; want 401", name, rec.Code)
			return
		}
		if method != http.MethodHead && strings.TrimSpace(rec.Body.String()) != `{"code":"unauthorized"}` {
			t.Errorf("%s body = %q", name, rec.Body.String())
		}
	}
	status := func(target string) int {
		return r.fetch(http.MethodGet, target, map[string]string{"Authorization": auth}).Code
	}

	refused("no bearer", http.MethodGet, du, "")
	refused("no bearer, HEAD", http.MethodHead, du, "")
	refused("unknown bearer", http.MethodGet, du, "Bearer not-a-token")
	refused("not a Bearer", http.MethodGet, du, "Basic "+r.token)
	// Who is asking comes first: an anonymous caller learns nothing about the
	// signature.
	refused("no bearer, bad signature", http.MethodGet, badSig, "")

	if got := status(badSig); got != http.StatusForbidden {
		t.Errorf("live bearer, bad signature = %d; want 403", got)
	}

	// The same token, on each way an account or device stops being live.
	for _, c := range []struct{ name, spoil, restore string }{
		{"expired token",
			`UPDATE access_tokens SET expires_at = now() - interval '1 minute' WHERE user_id = $1`,
			`UPDATE access_tokens SET expires_at = now() + interval '15 minutes' WHERE user_id = $1`},
		{"revoked device",
			`UPDATE devices SET revoked_at = now() WHERE user_id = $1`,
			`UPDATE devices SET revoked_at = NULL WHERE user_id = $1`},
		{"deactivated account",
			`UPDATE users SET deactivated_at = now() WHERE id = $1`,
			`UPDATE users SET deactivated_at = NULL WHERE id = $1`},
	} {
		// 200 first, so the 401 below is this change and nothing earlier.
		if got := status(du); got != http.StatusOK {
			t.Fatalf("before %s = %d; want 200", c.name, got)
		}
		if _, err := r.pool.Exec(r.ctx, c.spoil, r.ada); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		refused(c.name, http.MethodGet, du, auth)
		if _, err := r.pool.Exec(r.ctx, c.restore, r.ada); err != nil {
			t.Fatalf("restore after %s: %v", c.name, err)
		}
	}
}

func TestDeviceMediaLogsNeitherTheBearerNorTheSignature(t *testing.T) {
	r := newUploadRig(t)
	u, _ := r.sendImage(pngBytes(t, 12), nil)
	du := deviceMedia(t, u)

	// The rig's loggers discard. Rebuild over the same database with the
	// router's and the store's both captured, at debug.
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = setup(r.d.cfg, logger, store.New(r.pool, store.DefaultLimits(), logger))

	parsed, err := url.Parse(du)
	if err != nil {
		t.Fatal(err)
	}
	sig := parsed.Query().Get("sig")
	const unknown = "an-unknown-access-token"

	for _, c := range []struct {
		target, token string
		want          int
	}{
		{du, r.token, http.StatusOK},
		{du, unknown, http.StatusUnauthorized},
		{du + "x", r.token, http.StatusForbidden},
	} {
		if got := r.fetch(http.MethodGet, c.target, map[string]string{"Authorization": "Bearer " + c.token}).Code; got != c.want {
			t.Fatalf("GET = %d; want %d", got, c.want)
		}
	}

	out := logs.String()
	// The paths and the refusal are there, so the capture is real.
	for _, want := range []string{parsed.Path, "unknown credential"} {
		if !strings.Contains(out, want) {
			t.Fatalf("logs do not carry %q:\n%s", want, out)
		}
	}
	for name, secret := range map[string]string{"bearer": r.token, "refused bearer": unknown, "signature": sig} {
		if strings.Contains(out, secret) {
			t.Errorf("the %s was logged", name)
		}
	}
}
