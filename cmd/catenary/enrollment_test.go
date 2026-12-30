package main

// CANT-428 — "add a device" through the REAL router setup() builds, over a
// real database: whose account a minted token enrolls, who is refused and what
// they leave behind, the limit, the off switch, what reaches a log, and
// added_by on the list.
//
// NO FAILURE MESSAGE HERE QUOTES A MINTED RESPONSE OR A LOG LINE. Both can hold
// a live credential if the thing under test is broken.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/magos/catenary/internal/api"
	"github.com/magos/catenary/internal/config"
	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
)

const enrollTestOrigin = "https://direct.example.test"

func enrollmentFixture(t *testing.T) (context.Context, *pgxpool.Pool, *store.Store, http.Handler) {
	t.Helper()
	ctx, pool, st, d := processFixtureWith(t, slog.New(slog.DiscardHandler),
		func(c *config.Config) { c.EnrollOrigin = enrollTestOrigin })
	return ctx, pool, st, d.router
}

// signedIn enrolls one device for user through the invitation path.
func signedIn(ctx context.Context, t *testing.T, st *store.Store, h http.Handler, user uuid.UUID, name string) wire.EnrollResponse {
	t.Helper()
	issued, err := st.IssueEnrollmentToken(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	return enrollDevice(t, h, issued.Plaintext, name)
}

func mintAs(t *testing.T, h http.Handler, access wire.Token) (int, []byte) {
	t.Helper()
	return do(t, h, authed(t, http.MethodPost, "/devices/enrollment", string(access)))
}

func minted(t *testing.T, h http.Handler, access wire.Token) wire.DeviceEnrollmentResponse {
	t.Helper()
	code, body := mintAs(t, h, access)
	if code != http.StatusOK {
		t.Fatalf("POST /devices/enrollment = %d, want 200", code)
	}
	if _, err := wire.DecodeNamed("DeviceEnrollmentResponse", body); err != nil {
		t.Fatal("the answer is not a DeviceEnrollmentResponse")
	}
	var out wire.DeviceEnrollmentResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal("the answer does not decode")
	}
	return out
}

// tokenRows is every column a mint could write or supersede, for the whole
// table, so "wrote nothing" is a comparison of two strings.
func tokenRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(string_agg(concat_ws('|', id, user_id, superseded_at, redeemed_at, expires_at,
		         minted_by_device), E'\n' ORDER BY id), '')
		  FROM enrollment_tokens`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// OWN ACCOUNT ONLY. Ada asks, naming theo every way a request can, and gets a
// token that enrolls ada.
func TestAMintedTokenEnrollsTheCallerWhateverTheRequestNames(t *testing.T) {
	ctx, pool, st, h := enrollmentFixture(t)
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	theo := mkUser(ctx, t, pool, "theo", "Theo")
	adaDev := signedIn(ctx, t, st, h, ada, "Ada's laptop")
	theoDev := signedIn(ctx, t, st, h, theo, "Theo's phone")

	body, err := json.Marshal(map[string]string{
		"user_id": theo.String(), "device_id": string(theoDev.DeviceID),
		"minted_by_device": string(theoDev.DeviceID), "handle": "theo",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost,
		"/devices/enrollment?user_id="+theo.String()+"&device_id="+string(theoDev.DeviceID), bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+string(adaDev.AccessToken))
	req.Header.Set("X-User-Id", theo.String())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var mint wire.DeviceEnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &mint); err != nil {
		t.Fatal("the answer does not decode")
	}

	// The link's shape, which is what parseEnrollLink accepts.
	shape := regexp.MustCompile(`^` + regexp.QuoteMeta(enrollTestOrigin) + `/#enroll=[A-Za-z0-9_-]{43}$`)
	if !shape.MatchString(mint.Link) || !strings.HasSuffix(mint.Link, "="+string(mint.EnrollmentToken)) {
		t.Error("link is not <origin>/#enroll=<the same token>")
	}

	added := enrollDevice(t, h, string(mint.EnrollmentToken), "the new one")
	if string(added.UserID) != ada.String() {
		t.Fatalf("the minted token enrolled %s, want the caller %s", added.UserID, ada)
	}
	var mintedBy uuid.UUID
	if err := pool.QueryRow(ctx,
		`SELECT minted_by_device FROM enrollment_tokens WHERE redeemed_by_device = $1`,
		string(added.DeviceID)).Scan(&mintedBy); err != nil {
		t.Fatal(err)
	}
	if mintedBy.String() != string(adaDev.DeviceID) {
		t.Errorf("minted_by_device = %s, want the caller's %s", mintedBy, adaDev.DeviceID)
	}
	var theirs int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM enrollment_tokens WHERE user_id = $1`, theo).Scan(&theirs); err != nil {
		t.Fatal(err)
	}
	if theirs != 1 {
		t.Errorf("theo has %d token rows, want only their own invitation", theirs)
	}
}

// REFUSED CALLERS, as they arrive: already refused when the request is made.
func TestRefusedCallersWriteAndSupersedeNothing(t *testing.T) {
	ctx, pool, st, h := enrollmentFixture(t)

	bot := mkUser(ctx, t, pool, "argosy-bot", "Argosy")
	if _, err := pool.Exec(ctx, `UPDATE users SET kind = 'bot' WHERE id = $1`, bot); err != nil {
		t.Fatal(err)
	}
	botToken, err := st.IssueBotToken(ctx, bot)
	if err != nil {
		t.Fatalf("issue bot token: %v", err)
	}

	// Each person keeps a pending invitation, which a mint would supersede.
	refusedPerson := func(handle string, refuse func(user uuid.UUID, dev wire.EnrollResponse)) wire.Token {
		user := mkUser(ctx, t, pool, handle, handle)
		dev := signedIn(ctx, t, st, h, user, handle+"'s phone")
		if _, err := st.IssueEnrollmentToken(ctx, user); err != nil {
			t.Fatal(err)
		}
		refuse(user, dev)
		return dev.AccessToken
	}
	// By hand, so the pending row survives: an offboard would supersede it.
	gone := refusedPerson("gone", func(user uuid.UUID, _ wire.EnrollResponse) {
		if _, err := pool.Exec(ctx, `UPDATE users SET deactivated_at = now() WHERE id = $1`, user); err != nil {
			t.Fatal(err)
		}
	})
	revoked := refusedPerson("revoked", func(_ uuid.UUID, dev wire.EnrollResponse) {
		if _, err := st.RevokeDevice(ctx, uuid.MustParse(string(dev.DeviceID))); err != nil {
			t.Fatal(err)
		}
	})

	before := tokenRows(ctx, t, pool)
	for _, tc := range []struct {
		name  string
		token wire.Token
		want  int
	}{
		{"a bot", wire.Token(botToken.Plaintext), http.StatusForbidden},
		{"a deactivated person", gone, http.StatusUnauthorized},
		{"a revoked device", revoked, http.StatusUnauthorized},
		{"no credential", "", http.StatusUnauthorized},
	} {
		// Past the burst, so a refused caller is never answered 429 either.
		for range 4 {
			if code, _ := mintAs(t, h, tc.token); code != tc.want {
				t.Fatalf("%s: POST /devices/enrollment = %d, want %d", tc.name, code, tc.want)
			}
		}
	}
	if after := tokenRows(ctx, t, pool); after != before {
		t.Errorf("a refused caller changed enrollment_tokens:\nbefore\n%s\nafter\n%s", before, after)
	}
}

// REFUSED CALLERS, in the window: the revoke or offboard commits after the
// request authenticated and before the insert. The seam is wrapped so that the
// commit lands exactly there; authentication and the mint are the store's own.
func TestARevocationBetweenAuthenticationAndTheInsertStillRefuses(t *testing.T) {
	ctx, pool, st, _ := enrollmentFixture(t)

	type target struct{ user, device uuid.UUID }
	for i, tc := range []struct {
		name string
		do   func(target) error
	}{
		{"own revoke", func(x target) error { _, err := st.RevokeOwnDevice(ctx, x.user, x.device); return err }},
		{"admin revoke", func(x target) error { _, err := st.RevokeDevice(ctx, x.device); return err }},
		{"revoke others", func(x target) error { _, err := st.RevokeOtherDevices(ctx, x.user, uuid.New()); return err }},
		{"offboard", func(x target) error { _, err := st.DeactivateUser(ctx, x.user); return err }},
		{"deactivation alone", func(x target) error {
			_, err := pool.Exec(ctx, `UPDATE users SET deactivated_at = now() WHERE id = $1`, x.user)
			return err
		}},
	} {
		user := mkUser(ctx, t, pool, "racer"+string(rune('a'+i)), tc.name)
		issued, err := st.IssueEnrollmentToken(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		enrolled, err := st.RedeemEnrollment(ctx, issued.Plaintext, "phone")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.IssueEnrollmentToken(ctx, user); err != nil {
			t.Fatal(err)
		}

		var before string
		var mintErr error
		h := api.NewRouter(api.Deps{
			Logger: slog.New(slog.DiscardHandler),
			Caller: func(r *http.Request) (store.Caller, bool) {
				c, err := st.Authenticate(r.Context(), bearer(r))
				return c, err == nil
			},
			MintDeviceEnrollment: func(ctx context.Context, c store.Caller) (store.IssuedToken, error) {
				if err := tc.do(target{c.UserID, c.DeviceID}); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				before = tokenRows(ctx, t, pool)
				issued, err := st.MintDeviceEnrollment(ctx, c)
				mintErr = err
				return issued, err
			},
			EnrollOrigin: enrollTestOrigin,
		})

		code, _ := mintAs(t, h, wire.Token(enrolled.Access.Plaintext))
		if before == "" {
			t.Fatalf("%s: the request never reached the mint, so this proves nothing", tc.name)
		}
		if code != http.StatusUnauthorized || !errors.Is(mintErr, store.ErrUnauthorized) {
			t.Errorf("%s: status %d, want 401 from the store's own refusal", tc.name, code)
		}
		if after := tokenRows(ctx, t, pool); after != before {
			t.Errorf("%s: the refused mint changed enrollment_tokens", tc.name)
		}
	}
}

// RATE, through the real router.
func TestTheFourthMintIsRefusedAndTheThirdTokenStillRedeems(t *testing.T) {
	ctx, pool, st, h := enrollmentFixture(t)
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	theo := mkUser(ctx, t, pool, "theo", "Theo")
	adaDev := signedIn(ctx, t, st, h, ada, "Ada's laptop")
	theoDev := signedIn(ctx, t, st, h, theo, "Theo's phone")

	var last wire.DeviceEnrollmentResponse
	for range 3 {
		last = minted(t, h, adaDev.AccessToken)
	}
	before := tokenRows(ctx, t, pool)

	code, body := mintAs(t, h, adaDev.AccessToken)
	if code != http.StatusTooManyRequests {
		t.Fatalf("the fourth mint = %d, want 429", code)
	}
	if _, err := wire.DecodeNamed("ServerError", body); err != nil {
		t.Fatalf("the 429 body is not a ServerError: %v", err)
	}
	var se wire.ServerError
	if err := json.Unmarshal(body, &se); err != nil {
		t.Fatal(err)
	}
	if se.Code != wire.ErrorCodeRateLimited {
		t.Errorf("code = %q, want rate_limited", se.Code)
	}
	if se.RetryAfterSec == nil || *se.RetryAfterSec < 1 || *se.RetryAfterSec > 600 {
		t.Errorf("retry_after_sec is absent or out of range: %s", body)
	}
	if after := tokenRows(ctx, t, pool); after != before {
		t.Error("the refused mint changed enrollment_tokens")
	}

	minted(t, h, theoDev.AccessToken) // another account is unaffected
	enrollDevice(t, h, string(last.EnrollmentToken), "the third token")
}

// NO LEAK. Every log line the process writes, at debug, across a mint, a
// redemption and each refusal.
func TestNoLogLineCarriesAMintedTokenOrLink(t *testing.T) {
	ctx, pool, _, _ := enrollmentFixture(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st := store.New(pool, store.DefaultLimits(), logger)
	h := setup(config.Config{DatabaseURL: "unused", LogFormat: "json", EnrollOrigin: enrollTestOrigin},
		logger, st).router

	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	dev := signedIn(ctx, t, st, h, ada, "Ada's laptop")

	var secrets []string
	for range 3 {
		m := minted(t, h, dev.AccessToken)
		secrets = append(secrets, string(m.EnrollmentToken), m.Link)
	}
	mintAs(t, h, dev.AccessToken) // rate limited
	code, _ := do(t, h, enrollRequest(t, secrets[len(secrets)-2], "the new one"))
	if code != http.StatusOK {
		t.Fatalf("redeem = %d", code)
	}
	do(t, h, enrollRequest(t, secrets[0], "a superseded one")) // refused

	for i, line := range strings.Split(logs.String(), "\n") {
		for _, secret := range secrets {
			if strings.Contains(line, secret) {
				t.Fatalf("log line %d carries a minted token or link", i+1)
			}
		}
		if strings.Contains(line, "#enroll=") {
			t.Fatalf("log line %d carries a link", i+1)
		}
	}
	// The control: the capture does see the lines this is about.
	for _, want := range []string{
		"device enrollment enabled", "enrollment token minted", "rate limited", "device enrolled",
		`"path":"/devices/enrollment"`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no log line says %q, so the search above proved less than it claims", want)
		}
	}
}

// OFF SWITCH, server half.
func TestWithNoEnrollOriginThereIsNoRouteAndNoFlag(t *testing.T) {
	ctx, pool, st, h := authFixture(t) // no EnrollOrigin
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	dev := signedIn(ctx, t, st, h, ada, "Ada's laptop")
	before := tokenRows(ctx, t, pool)

	for _, token := range []wire.Token{dev.AccessToken, ""} {
		if code, _ := mintAs(t, h, token); code != http.StatusMethodNotAllowed {
			t.Errorf("POST /devices/enrollment with the feature off = %d, want 405", code)
		}
	}
	code, body := do(t, h, authed(t, http.MethodGet, "/devices", string(dev.AccessToken)))
	if code != http.StatusOK {
		t.Fatalf("GET /devices = %d", code)
	}
	if bytes.Contains(body, []byte("can_add_device")) {
		t.Errorf("GET /devices names can_add_device with the feature off: %s", body)
	}
	if after := tokenRows(ctx, t, pool); after != before {
		t.Error("a request to the absent route changed enrollment_tokens")
	}
}

func TestWithAnEnrollOriginOnlyAPersonIsToldTheyCanAddADevice(t *testing.T) {
	ctx, pool, st, h := enrollmentFixture(t)
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	dev := signedIn(ctx, t, st, h, ada, "Ada's laptop")
	bot := mkUser(ctx, t, pool, "argosy-bot", "Argosy")
	if _, err := pool.Exec(ctx, `UPDATE users SET kind = 'bot' WHERE id = $1`, bot); err != nil {
		t.Fatal(err)
	}
	botToken, err := st.IssueBotToken(ctx, bot)
	if err != nil {
		t.Fatal(err)
	}

	list := func(token string) wire.DeviceListResponse {
		t.Helper()
		code, body := do(t, h, authed(t, http.MethodGet, "/devices", token))
		if code != http.StatusOK {
			t.Fatalf("GET /devices = %d: %s", code, body)
		}
		if _, err := wire.DecodeNamed("DeviceListResponse", body); err != nil {
			t.Fatalf("not a DeviceListResponse: %v", err)
		}
		var out wire.DeviceListResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := list(string(dev.AccessToken)).CanAddDevice; got == nil || !*got {
		t.Error("a person is not told can_add_device")
	}
	if got := list(botToken.Plaintext).CanAddDevice; got != nil {
		t.Errorf("a bot is answered can_add_device = %v, want it omitted", *got)
	}
	code, _ := do(t, h, authed(t, http.MethodGet, "/devices", ""))
	if code != http.StatusUnauthorized {
		t.Errorf("unauthenticated GET /devices = %d, want 401", code)
	}
}

// ADDED FROM, server half: present for a device enrolled with a self-minted
// token, absent otherwise, and it outlives the minter.
func TestTheDeviceListSaysWhichDeviceAddedEachOne(t *testing.T) {
	ctx, pool, st, h := enrollmentFixture(t)
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	first := signedIn(ctx, t, st, h, ada, "Ada's laptop")
	mint := minted(t, h, first.AccessToken)
	second := enrollDevice(t, h, string(mint.EnrollmentToken), "Ada's phone")

	check := func() {
		t.Helper()
		code, body := do(t, h, authed(t, http.MethodGet, "/devices", string(second.AccessToken)))
		if code != http.StatusOK {
			t.Fatalf("GET /devices = %d: %s", code, body)
		}
		var raw struct {
			Devices []map[string]any `json:"devices"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Fatal(err)
		}
		if len(raw.Devices) != 2 {
			t.Fatalf("%d devices, want 2", len(raw.Devices))
		}
		for _, d := range raw.Devices {
			by, present := d["added_by"]
			switch d["id"] {
			case string(first.DeviceID):
				if present {
					t.Errorf("the invited device carries added_by %v", by)
				}
			case string(second.DeviceID):
				if by != string(first.DeviceID) {
					t.Errorf("added_by = %v, want %s", by, first.DeviceID)
				}
			default:
				t.Errorf("unknown device %v", d["id"])
			}
		}
	}
	check()
	if _, err := st.RevokeDevice(ctx, uuid.MustParse(string(first.DeviceID))); err != nil {
		t.Fatal(err)
	}
	check()
}
