package api

// CANT-428 — the mint route's own half, with no database: the status mapping,
// the limiter's refill, and what reaches a log line. What the store refuses and
// writes is cmd/catenary's enrollment_test.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
)

// enrollSecret stands in for a minted token. Failure messages here never quote
// a response or a log, so it is not printed even as a fixture.
var enrollSecret = strings.Repeat("S", 43)

type mintRig struct {
	h     http.Handler
	logs  *bytes.Buffer
	now   time.Time
	calls int
	err   error
}

func newMintRig(t *testing.T, caller *store.Caller) *mintRig {
	t.Helper()
	rig := &mintRig{logs: &bytes.Buffer{}, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	rig.h = NewRouter(Deps{
		Logger: slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Caller: func(*http.Request) (store.Caller, bool) { return *caller, caller.UserID != uuid.Nil },
		MintDeviceEnrollment: func(_ context.Context, c store.Caller) (store.IssuedToken, error) {
			rig.calls++
			if c.IsBot() {
				return store.IssuedToken{}, store.ErrBotCannotEnroll
			}
			if rig.err != nil {
				return store.IssuedToken{}, rig.err
			}
			return store.IssuedToken{Plaintext: enrollSecret, ExpiresAt: rig.now.Add(10 * time.Minute)}, nil
		},
		EnrollOrigin: "https://direct.example.test:8443",
		EnrollClock:  func() time.Time { return rig.now },
	})
	return rig
}

func (rig *mintRig) post() *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	// A Host the link must not be built from.
	req := httptest.NewRequest(http.MethodPost, "https://attacker.example/devices/enrollment", nil)
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *mintRig) noSecretInLogs(t *testing.T) {
	t.Helper()
	logs := rig.logs.String()
	if strings.Contains(logs, enrollSecret) || strings.Contains(logs, "#enroll=") {
		t.Error("a log line carries the token or the link")
	}
}

func person() store.Caller {
	return store.Caller{UserID: uuid.New(), DeviceID: uuid.New(), Kind: "person"}
}

func TestMintingAnswersTheWireShapeFromTheConfiguredOrigin(t *testing.T) {
	caller := person()
	rig := newMintRig(t, &caller)

	rec := rig.post()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if _, err := wire.DecodeNamed("DeviceEnrollmentResponse", rec.Body.Bytes()); err != nil {
		t.Fatal("the body is not a DeviceEnrollmentResponse")
	}
	var got wire.DeviceEnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal("the body does not decode")
	}
	if string(got.EnrollmentToken) != enrollSecret {
		t.Error("enrollment_token is not the minted token")
	}
	if got.Link != "https://direct.example.test:8443/#enroll="+enrollSecret {
		t.Error("link is not <configured origin>/#enroll=<token>")
	}
	if got.EnrollmentExpiresAt != "2026-01-01T00:10:00.000Z" {
		t.Errorf("enrollment_expires_at = %q", got.EnrollmentExpiresAt)
	}
	rig.noSecretInLogs(t)
}

func TestTheMintRouteMapsEachRefusalAndLeaksNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller store.Caller
		err    error
		status int
		calls  int
	}{
		{name: "no live credential", caller: store.Caller{}, status: http.StatusUnauthorized},
		{name: "a bot", caller: store.Caller{UserID: uuid.New(), Kind: "bot"}, status: http.StatusForbidden, calls: 1},
		{name: "refused under lock", caller: person(), err: store.ErrUnauthorized, status: http.StatusUnauthorized, calls: 1},
		{name: "our fault", caller: person(), err: errors.New("disk on fire"), status: http.StatusInternalServerError, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newMintRig(t, &tc.caller)
			rig.err = tc.err
			rec := rig.post()
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if rig.calls != tc.calls {
				t.Errorf("store calls = %d, want %d", rig.calls, tc.calls)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			rig.noSecretInLogs(t)
		})
	}
}

// A bot is refused for what it is every time, never for how often it asked.
func TestABotIsNeverAnsweredAsRateLimited(t *testing.T) {
	bot := store.Caller{UserID: uuid.New(), Kind: "bot"}
	rig := newMintRig(t, &bot)
	for i := range enrollMintBurst + 3 {
		if code := rig.post().Code; code != http.StatusForbidden {
			t.Fatalf("bot request %d = %d, want 403", i+1, code)
		}
	}
}

func TestTheMintLimitIsThreeThenOneEveryTenMinutesPerAccount(t *testing.T) {
	caller := person()
	ada := caller.UserID
	rig := newMintRig(t, &caller)

	mint := func(want int) *httptest.ResponseRecorder {
		t.Helper()
		calls := rig.calls
		rec := rig.post()
		if rec.Code != want {
			t.Fatalf("status = %d, want %d", rec.Code, want)
		}
		if want == http.StatusTooManyRequests && rig.calls != calls {
			t.Fatal("a refused mint reached the store, which would replace the previous token")
		}
		return rec
	}
	refused := func(wantSecs int64) {
		t.Helper()
		rec := mint(http.StatusTooManyRequests)
		if _, err := wire.DecodeNamed("ServerError", rec.Body.Bytes()); err != nil {
			t.Fatalf("the 429 body is not a ServerError: %v", err)
		}
		var se wire.ServerError
		if err := json.Unmarshal(rec.Body.Bytes(), &se); err != nil {
			t.Fatal(err)
		}
		if se.Code != wire.ErrorCodeRateLimited || se.RetryAfterSec == nil || *se.RetryAfterSec != wantSecs {
			t.Fatalf("429 body = %s, want rate_limited with retry_after_sec %d", rec.Body, wantSecs)
		}
		if got := rec.Header().Get("Retry-After"); got == "" {
			t.Error("no Retry-After header")
		}
	}

	for range 3 {
		mint(http.StatusOK)
	}
	refused(600)

	rig.now = rig.now.Add(10*time.Minute - 500*time.Millisecond)
	refused(1) // rounded up, never 0
	rig.now = rig.now.Add(500 * time.Millisecond)
	mint(http.StatusOK)
	refused(600)

	// Another account has its own bucket, and leaves this one where it was.
	caller = person()
	for range 3 {
		mint(http.StatusOK)
	}
	// Another device on the same account does not have its own.
	caller = store.Caller{UserID: ada, DeviceID: uuid.New(), Kind: "person"}
	refused(600)

	// A long idle refills to the burst and no further.
	rig.now = rig.now.Add(24 * time.Hour)
	for range 3 {
		mint(http.StatusOK)
	}
	refused(600)
	rig.noSecretInLogs(t)
	if !strings.Contains(rig.logs.String(), "rate limited") {
		t.Error("the limiter refused without saying so in the log")
	}
}

func TestPruningDropsOnlyBucketsThatHaveRefilled(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := newEnrollLimiter(func() time.Time { return now })

	spent := uuid.New()
	for range enrollMintBurst {
		l.allow(spent)
	}
	for range maxIdleEnrollBuckets - 1 {
		l.allow(uuid.New())
	}
	// Ten minutes on, every single-mint bucket is full again and spent is not.
	now = now.Add(enrollMintInterval)
	l.allow(uuid.New())
	if n := len(l.full); n != 2 {
		t.Fatalf("%d buckets after pruning, want the spent one and the new one", n)
	}
	if ok, _ := l.allow(spent); !ok {
		t.Fatal("the spent account refilled by one and was refused")
	}
	if ok, _ := l.allow(spent); ok {
		t.Fatal("pruning forgot what the spent account had used")
	}
}

// The route exists only with an origin, a store seam and a Caller.
func TestTheMintRouteNeedsAllThreeOfItsSeams(t *testing.T) {
	full := Deps{
		Logger:          discardLogger(),
		Caller:          func(*http.Request) (store.Caller, bool) { return store.Caller{}, false },
		CallerID:        func(*http.Request) (uuid.UUID, bool) { return uuid.Nil, false },
		UpdateOwnDevice: func(context.Context, uuid.UUID, uuid.UUID, store.DevicePatch) (bool, error) { return false, nil },
		MintDeviceEnrollment: func(context.Context, store.Caller) (store.IssuedToken, error) {
			return store.IssuedToken{}, nil
		},
		EnrollOrigin: "https://direct.example.test",
	}
	post := func(d Deps) int {
		rec := httptest.NewRecorder()
		NewRouter(d).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/devices/enrollment", nil))
		return rec.Code
	}
	if code := post(full); code != http.StatusUnauthorized {
		t.Fatalf("wired and unauthenticated = %d, want 401", code)
	}
	for name, strip := range map[string]func(*Deps){
		"no origin": func(d *Deps) { d.EnrollOrigin = "" },
		"no mint":   func(d *Deps) { d.MintDeviceEnrollment = nil },
		"no caller": func(d *Deps) { d.Caller = nil },
	} {
		d := full
		strip(&d)
		if code := post(d); code != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want the mux's 405", name, code)
		}
	}
}
