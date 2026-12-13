package store

// CANT-51 — one token per device, the newest registration takes a token over,
// and a revoked device or a deactivated account is never addressed.

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func targetTokens(ctx context.Context, t *testing.T, st *Store, handle string) map[uuid.UUID]string {
	t.Helper()
	got, err := st.PushTargetsForHandle(ctx, handle)
	if err != nil {
		t.Fatal(err)
	}
	out := map[uuid.UUID]string{}
	for _, p := range got {
		out[p.DeviceID] = p.Token
	}
	return out
}

func TestPushTokensArePerDeviceAndRotate(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	eve := mkUser(ctx, t, pool, "eve")
	phone := mkDevice(ctx, t, pool, ada, "Phone")
	tablet := mkDevice(ctx, t, pool, ada, "Tablet")
	theirs := mkDevice(ctx, t, pool, eve, "Eve's phone")

	set := func(user, device uuid.UUID, token string, want bool) {
		t.Helper()
		ok, err := st.SetPushToken(ctx, user, device, token)
		if err != nil || ok != want {
			t.Fatalf("set %q = %v, %v; want %v", token, ok, err, want)
		}
	}
	set(ada, phone, "a", true)
	set(ada, tablet, "b", true)
	set(ada, phone, "a2", true)
	if got := targetTokens(ctx, t, st, "ada"); len(got) != 2 || got[phone] != "a2" || got[tablet] != "b" {
		t.Errorf("after a rotation: %v", got)
	}
	// Not the caller's device: nothing is written and nobody loses a token.
	set(eve, phone, "a2", false)
	if got := targetTokens(ctx, t, st, "ada"); got[phone] != "a2" {
		t.Errorf("another account changed ada's registration: %v", got)
	}
	// The same install enrolled again is a new device with the same token.
	set(eve, theirs, "b", true)
	if got := targetTokens(ctx, t, st, "ada"); len(got) != 1 {
		t.Errorf("the old registration of a taken-over token is still addressed: %v", got)
	}
	if err := st.ForgetPushToken(ctx, "a2"); err != nil {
		t.Fatal(err)
	}
	if got := targetTokens(ctx, t, st, "ada"); len(got) != 0 {
		t.Errorf("a forgotten token is still addressed: %v", got)
	}
	if _, err := st.SetPushToken(ctx, ada, phone, ""); err != ErrPushTokenInvalid {
		t.Errorf("empty token: %v", err)
	}
}

func TestARevokedDeviceOrDeactivatedAccountIsNeverAddressed(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	phone := mkDevice(ctx, t, pool, ada, "Phone")
	tablet := mkDevice(ctx, t, pool, ada, "Tablet")
	for device, token := range map[uuid.UUID]string{phone: "a", tablet: "b"} {
		if _, err := st.SetPushToken(ctx, ada, device, token); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.RevokeOwnDevice(ctx, ada, phone); err != nil {
		t.Fatal(err)
	}
	if got := targetTokens(ctx, t, st, "ada"); len(got) != 1 || got[tablet] != "b" {
		t.Errorf("after revoking the phone: %v", got)
	}
	if ok, err := st.SetPushToken(ctx, ada, phone, "c"); err != nil || ok {
		t.Errorf("a revoked device registered: %v, %v", ok, err)
	}
	if _, err := st.DeactivateUser(ctx, ada); err != nil {
		t.Fatal(err)
	}
	if got := targetTokens(ctx, t, st, "ada"); len(got) != 0 {
		t.Errorf("a deactivated account is addressed: %v", got)
	}
}
