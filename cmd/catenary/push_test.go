package main

// CANT-51 through the real router and against the fake FCM: a device registers
// with its own credential, a wake reaches it, a new token replaces the old one,
// and a revoked device stops receiving.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/config"
	"github.com/magos/catenary/internal/push"
	"github.com/magos/catenary/internal/push/pushtest"
	"github.com/magos/catenary/internal/wire"
)

func pushRequest(t *testing.T, method, access, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, "/push-token", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+access)
	return req
}

func TestAPushTokenRegistrationRoundTrip(t *testing.T) {
	fake, err := pushtest.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	ctx, pool, st, d := processFixtureWith(t, slog.New(slog.DiscardHandler),
		func(c *config.Config) { c.FCMServiceAccount = fake.Credential })
	h := d.router
	account, err := push.ParseAccount(fake.Credential)
	if err != nil {
		t.Fatal(err)
	}
	sender := push.NewSenderAt(account, fake.Server.URL, nil)

	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	issued, err := st.IssueEnrollmentToken(ctx, ada)
	if err != nil {
		t.Fatal(err)
	}
	dev := enrollDevice(t, h, issued.Plaintext, "Phone")

	register := func(token string) {
		t.Helper()
		code, body := do(t, h, pushRequest(t, http.MethodPut, string(dev.AccessToken), `{"token":"`+token+`"}`))
		if code != http.StatusNoContent {
			t.Fatalf("PUT /push-token = %d: %s", code, body)
		}
	}
	wake := func() (string, error) {
		var out bytes.Buffer
		err := pushTest(ctx, st, sender, "ada", &out)
		return out.String(), err
	}

	register("first-token")
	out, err := wake()
	if err != nil {
		t.Fatalf("push test: %v (%s)", err, out)
	}
	if strings.Contains(out, "first-token") {
		t.Errorf("the command prints a token: %s", out)
	}
	register("second-token")
	if _, err := wake(); err != nil {
		t.Fatal(err)
	}
	sends := fake.Sends()
	if len(sends) != 2 || sends[0].Token != "first-token" || sends[1].Token != "second-token" {
		t.Fatalf("sends = %+v, want one to each token in turn", sends)
	}

	// A token FCM says is dead is reported, not silently kept as delivered.
	fake.Unregister("second-token")
	if out, err := wake(); err == nil {
		t.Errorf("an unregistered token reported as accepted: %s", out)
	}

	register("third-token")
	if _, err := st.RevokeDevice(ctx, uuid.MustParse(string(dev.DeviceID))); err != nil {
		t.Fatal(err)
	}
	before := len(fake.Sends())
	if _, err := wake(); err == nil || len(fake.Sends()) != before {
		t.Errorf("a revoked device was woken (err %v, sends %d -> %d)", err, before, len(fake.Sends()))
	}
	if code, _ := do(t, h, pushRequest(t, http.MethodPut, string(dev.AccessToken), `{"token":"again"}`)); code != http.StatusUnauthorized {
		t.Errorf("a revoked device registered: %d", code)
	}
}

func TestPushTokenRefusals(t *testing.T) {
	fake, err := pushtest.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	ctx, pool, st, d := processFixtureWith(t, slog.New(slog.DiscardHandler),
		func(c *config.Config) { c.FCMServiceAccount = fake.Credential })
	h := d.router
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	issued, err := st.IssueEnrollmentToken(ctx, ada)
	if err != nil {
		t.Fatal(err)
	}
	dev := enrollDevice(t, h, issued.Plaintext, "Phone")
	_, botToken := mkBot(ctx, t, pool, st, "argosy-bot", "Argosy")

	access := string(dev.AccessToken)
	for name, tc := range map[string]struct {
		req  *http.Request
		want int
	}{
		"no credential": {httptest.NewRequest(http.MethodPut, "/push-token", strings.NewReader(`{"token":"t"}`)), http.StatusUnauthorized},
		"a bot":         {pushRequest(t, http.MethodPut, botToken, `{"token":"t"}`), http.StatusBadRequest},
		"no token":      {pushRequest(t, http.MethodPut, access, `{}`), http.StatusBadRequest},
		"too long":      {pushRequest(t, http.MethodPut, access, `{"token":"`+strings.Repeat("a", 4097)+`"}`), http.StatusBadRequest},
		"delete none":   {pushRequest(t, http.MethodDelete, access, ""), http.StatusNoContent},
	} {
		if code, body := do(t, h, tc.req); code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.want)
		}
	}
}

// With no service account there is no route and nothing to send with.
func TestPushIsOffUnlessConfigured(t *testing.T) {
	_, _, _, h := authFixture(t)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		code, _ := do(t, h, pushRequest(t, method, "x", `{"token":"t"}`))
		if code != http.StatusNotFound {
			t.Errorf("%s /push-token = %d, want 404 with push off", method, code)
		}
	}
}

func enrollDevice(t *testing.T, h http.Handler, enrollmentToken, name string) wire.EnrollResponse {
	t.Helper()
	code, body := do(t, h, enrollRequest(t, enrollmentToken, name))
	if code != http.StatusOK {
		t.Fatalf("enroll %s = %d: %s", name, code, body)
	}
	var out wire.EnrollResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("enroll response: %v", err)
	}
	return out
}

// CANT-52: a committed message wakes the other member's device and nobody
// else's, through the real listener, with no socket open anywhere.
func TestANewMessageWakesTheOtherMembersDevices(t *testing.T) {
	fake, err := pushtest.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	ctx, pool, st, d := processFixtureWith(t, slog.New(slog.DiscardHandler), func(c *config.Config) {
		c.FCMServiceAccount, c.FCMEndpoint = fake.Credential, fake.Server.URL
	})
	lctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = d.listener.Run(lctx) }()
	go func() { defer wg.Done(); d.push.Run(lctx) }()
	t.Cleanup(func() { stop(); wg.Wait() })

	person := func(handle, name, token string, muted bool) uuid.UUID {
		t.Helper()
		id := mkUser(ctx, t, pool, handle, name)
		issued, err := st.IssueEnrollmentToken(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		dev := enrollDevice(t, d.router, issued.Plaintext, "Phone")
		code, body := do(t, d.router, pushRequest(t, http.MethodPut, string(dev.AccessToken), `{"token":"`+token+`"}`))
		if code != http.StatusNoContent {
			t.Fatalf("PUT /push-token = %d: %s", code, body)
		}
		return id
	}
	ada := person("ada", "Ada Lovelace", "ada-phone", false)
	theo := person("theo", "Theo", "theo-phone", false)
	mute := person("mute", "Mute", "muted-phone", true)
	outsider := person("out", "Outsider", "outsider-phone", false)
	room := mkGroup(ctx, t, pool, "Operations", ada, theo, mute)
	other := mkGroup(ctx, t, pool, "Elsewhere", ada, outsider)
	if _, err := pool.Exec(ctx, `UPDATE conversation_members SET muted = true WHERE user_id = $1`, mute); err != nil {
		t.Fatal(err)
	}

	// The listener is up once a wake arrives; until then keep sending.
	waitFor := func(token string, send func()) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			send()
			for range 20 {
				for _, s := range fake.Sends() {
					if s.Token == token {
						return
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			if time.Now().After(deadline) {
				t.Fatalf("no wake for %s: %d sends", token, len(fake.Sends()))
			}
		}
	}
	const text = "words that must not leave the estate"
	waitFor("theo-phone", func() { send(ctx, t, st, room, ada, text) })
	// A later wake elsewhere puts everything before it through the queue.
	waitFor("outsider-phone", func() { send(ctx, t, st, other, ada, text) })

	for _, s := range fake.Sends() {
		if s.Token == "ada-phone" || s.Token == "muted-phone" {
			t.Errorf("woke %s", s.Token)
		}
		for _, leak := range []string{text, "Operations", "Ada", room.String(), ada.String()} {
			if strings.Contains(string(s.Body), leak) {
				t.Errorf("a wake carries %q: %s", leak, s.Body)
			}
		}
	}
}
