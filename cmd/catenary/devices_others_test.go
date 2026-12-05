package main

// CANT-395 through the real router: the route is registered, answers the
// generated wire type, keeps the calling device, leaves another account alone.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/wire"
)

func TestRevokeOthersThroughTheSurface(t *testing.T) {
	ctx, pool, st, h := authFixture(t)
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	theo := mkUser(ctx, t, pool, "theo", "Theo")

	enroll := func(user uuid.UUID, name string) wire.EnrollResponse {
		issued, err := st.IssueEnrollmentToken(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		code, body := do(t, h, enrollRequest(t, issued.Plaintext, name))
		if code != http.StatusOK {
			t.Fatalf("enroll %s = %d: %s", name, code, body)
		}
		var e wire.EnrollResponse
		if err := json.Unmarshal(body, &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	here := enroll(ada, "Laptop")
	phone := enroll(ada, "Phone")
	theirs := enroll(theo, "Theo's phone")
	// A live enrollment token for ada, which must survive.
	if _, err := st.IssueEnrollmentToken(ctx, ada); err != nil {
		t.Fatal(err)
	}

	code, body := do(t, h, authed(t, http.MethodPost, "/devices/revoke-others", string(here.AccessToken)))
	if code != http.StatusOK {
		t.Fatalf("revoke-others = %d: %s", code, body)
	}
	if _, err := wire.DecodeNamed("DeviceRevokeOthersResponse", body); err != nil {
		t.Fatalf("not a DeviceRevokeOthersResponse: %v\n%s", err, body)
	}
	var resp wire.DeviceRevokeOthersResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Revoked != 1 {
		t.Errorf("revoked = %d, want 1", resp.Revoked)
	}

	if code, _ := do(t, h, authed(t, http.MethodGet, "/sync?after=0", string(here.AccessToken))); code != http.StatusOK {
		t.Errorf("the calling device stopped working: %d", code)
	}
	if code, _ := do(t, h, authed(t, http.MethodGet, "/sync?after=0", string(phone.AccessToken))); code != http.StatusUnauthorized {
		t.Errorf("the other device still authenticates: %d", code)
	}
	if code, _ := do(t, h, authed(t, http.MethodGet, "/sync?after=0", string(theirs.AccessToken))); code != http.StatusOK {
		t.Errorf("another account's device was revoked: %d", code)
	}
	var live int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM enrollment_tokens
		WHERE user_id = $1 AND superseded_at IS NULL AND redeemed_at IS NULL`, ada).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if live != 1 {
		t.Errorf("%d live enrollment tokens for ada, want 1", live)
	}

	// Repeat: 0. Unauthenticated: 401.
	_, body = do(t, h, authed(t, http.MethodPost, "/devices/revoke-others", string(here.AccessToken)))
	if err := json.Unmarshal(body, &resp); err != nil || resp.Revoked != 0 {
		t.Errorf("repeat = %+v (%v), want revoked 0", resp, err)
	}
	if code, _ := do(t, h, httptest.NewRequest(http.MethodPost, "/devices/revoke-others", nil)); code != http.StatusUnauthorized {
		t.Errorf("unauthenticated = %d, want 401", code)
	}
}

func TestRevokeOthersForABotRevokesNothing(t *testing.T) {
	ctx, pool, st, h := authFixture(t)
	bot := mkUser(ctx, t, pool, "argosy-bot", "Argosy")
	if _, err := pool.Exec(ctx, `UPDATE users SET kind = 'bot' WHERE id = $1`, bot); err != nil {
		t.Fatal(err)
	}
	token, err := st.IssueBotToken(ctx, bot)
	if err != nil {
		t.Fatal(err)
	}
	code, body := do(t, h, authed(t, http.MethodPost, "/devices/revoke-others", token.Plaintext))
	if code != http.StatusOK {
		t.Fatalf("bot revoke-others = %d: %s", code, body)
	}
	var resp wire.DeviceRevokeOthersResponse
	if err := json.Unmarshal(body, &resp); err != nil || resp.Revoked != 0 {
		t.Errorf("bot = %+v (%v), want revoked 0", resp, err)
	}
}
