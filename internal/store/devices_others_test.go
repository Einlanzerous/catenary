package store

// CANT-395 — sign out everywhere else.

import (
	"testing"

	"github.com/google/uuid"
)

func TestRevokeOtherDevicesRevokesTheCallersOthersAndPublishesEach(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	theo := mkUser(ctx, t, pool, "theo")
	here := mkDevice(ctx, t, pool, ada, "This laptop")
	phone := mkDevice(ctx, t, pool, ada, "Pixel 8 Pro")
	tablet := mkDevice(ctx, t, pool, ada, "Tablet")
	old := mkDevice(ctx, t, pool, ada, "Already gone")
	theirs := mkDevice(ctx, t, pool, theo, "Theo's phone")
	if _, err := st.RevokeDevice(ctx, old); err != nil {
		t.Fatal(err)
	}
	// A live enrollment token, which must stay live: this is not the offboard sweep.
	if _, err := st.IssueEnrollmentToken(ctx, ada); err != nil {
		t.Fatal(err)
	}

	var n int64
	got := revocationsDuring(ctx, t, pool, func() {
		var err error
		if n, err = st.RevokeOtherDevices(ctx, ada, here); err != nil {
			t.Errorf("revoke other devices: %v", err)
		}
	})
	if n != 2 {
		t.Errorf("revoked = %d, want 2 (the phone and the tablet; the keeper, the already-revoked and theo's are not counted)", n)
	}
	seen := map[uuid.UUID]bool{}
	for _, p := range got {
		if p.DeviceID == nil {
			t.Fatalf("a revocation without a device id: %+v", p)
		}
		seen[*p.DeviceID] = true
	}
	if len(got) != 2 || !seen[phone] || !seen[tablet] {
		t.Errorf("published %d revocations %v, want exactly one each for the phone and the tablet", len(got), seen)
	}

	live := func(id uuid.UUID) bool {
		return countRows(ctx, t, pool, `SELECT count(*) FROM devices WHERE id = $1 AND revoked_at IS NULL`, id) == 1
	}
	if !live(here) {
		t.Error("the calling device was revoked")
	}
	if live(phone) || live(tablet) {
		t.Error("another device of the caller is still live")
	}
	if !live(theirs) {
		t.Fatal("ANOTHER ACCOUNT'S DEVICE WAS REVOKED. user_id must be in the write")
	}
	if c := countRows(ctx, t, pool,
		`SELECT count(*) FROM enrollment_tokens WHERE user_id = $1 AND superseded_at IS NULL AND redeemed_at IS NULL`, ada); c != 1 {
		t.Errorf("%d live enrollment tokens, want 1: sign out elsewhere must not supersede them", c)
	}

	// Idempotent: a repeat revokes and publishes nothing.
	got = revocationsDuring(ctx, t, pool, func() {
		if n, err := st.RevokeOtherDevices(ctx, ada, here); err != nil || n != 0 {
			t.Errorf("repeat = %d, %v; want 0, nil", n, err)
		}
	})
	if len(got) != 0 {
		t.Errorf("a repeat published %d revocations, want none", len(got))
	}
}

func TestRevokeOtherDevicesForACallerWithNoDeviceTouchesNothing(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	phone := mkDevice(ctx, t, pool, ada, "Pixel 8 Pro")

	n, err := st.RevokeOtherDevices(ctx, ada, uuid.Nil)
	if err != nil || n != 0 {
		t.Fatalf("no-device caller = %d, %v; want 0, nil", n, err)
	}
	if c := countRows(ctx, t, pool, `SELECT count(*) FROM devices WHERE id = $1 AND revoked_at IS NULL`, phone); c != 1 {
		t.Error("a caller with no device revoked someone's device")
	}
}
