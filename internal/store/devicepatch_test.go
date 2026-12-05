package store

// CANT-394 — the own-device PATCH and the throttled last_seen_at write.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func strp(s string) *string { return &s }

func TestUpdateOwnDeviceRenamesAndRecordsKindAndClientAndListsThem(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	phone := mkDevice(ctx, t, pool, ada, "Pixel")

	got, err := st.DevicesFor(ctx, ada)
	if err != nil || len(got) != 1 {
		t.Fatalf("devices for = %v, %v", got, err)
	}
	if got[0].Kind != nil || got[0].Client != nil || got[0].LastSeenAt != nil {
		t.Errorf("a device that never reported lists %+v, want kind, client and last seen all nil", got[0])
	}

	if ok, err := st.UpdateOwnDevice(ctx, ada, phone, DevicePatch{
		Name: strp("Pixel 9"), Kind: strp("android"), Client: strp("CATENARY 0.9")}); err != nil || !ok {
		t.Fatalf("update = (%v, %v)", ok, err)
	}
	// Absent fields leave the column alone, and nothing clears kind or client.
	if ok, err := st.UpdateOwnDevice(ctx, ada, phone, DevicePatch{Name: strp("Pixel 9 Pro")}); err != nil || !ok {
		t.Fatalf("name-only update = (%v, %v)", ok, err)
	}
	got, _ = st.DevicesFor(ctx, ada)
	d := got[0]
	if d.Name != "Pixel 9 Pro" || d.Kind == nil || *d.Kind != "android" || d.Client == nil || *d.Client != "CATENARY 0.9" {
		t.Errorf("row = %+v, want renamed with kind and client kept", d)
	}
}

func TestUpdateOwnDeviceGivesOneAnswerForNotYoursUnknownAndRevoked(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	theo := mkUser(ctx, t, pool, "theo")
	theirs := mkDevice(ctx, t, pool, theo, "Theo's phone")
	dead := mkDevice(ctx, t, pool, ada, "Old")
	if _, err := st.RevokeDevice(ctx, dead); err != nil {
		t.Fatal(err)
	}

	for name, id := range map[string]uuid.UUID{"not yours": theirs, "unknown": uuid.New(), "revoked": dead} {
		ok, err := st.UpdateOwnDevice(ctx, ada, id, DevicePatch{Name: strp("pwned"), Kind: strp("web")})
		if err != nil || ok {
			t.Errorf("%s: (%v, %v), want (false, nil)", name, ok, err)
		}
	}
	var name string
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT name, kind FROM devices WHERE id = $1`, theirs).Scan(&name, &kind); err != nil {
		t.Fatal(err)
	}
	if name != "Theo's phone" || kind != nil {
		t.Errorf("another account's device changed: name=%q kind=%v", name, kind)
	}
	if err := pool.QueryRow(ctx, `SELECT name FROM devices WHERE id = $1`, dead).Scan(&name); err != nil || name != "Old" {
		t.Errorf("a revoked device was edited: %q, %v", name, err)
	}
}

func TestUpdateOwnDeviceRefusesBadInput(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	ada := mkUser(ctx, t, pool, "ada")
	phone := mkDevice(ctx, t, pool, ada, "Pixel")
	for name, tc := range map[string]struct {
		p    DevicePatch
		want error
	}{
		"empty":          {DevicePatch{}, ErrDevicePatchEmpty},
		"empty name":     {DevicePatch{Name: strp("")}, ErrDeviceNameRequired},
		"name over 128":  {DevicePatch{Name: strp(strings.Repeat("x", MaxDeviceNameBytes+1))}, ErrDeviceNameRequired},
		"bad kind":       {DevicePatch{Kind: strp("ios")}, ErrDeviceKindInvalid},
		"client over 64": {DevicePatch{Client: strp(strings.Repeat("x", 65))}, ErrDeviceClientInvalid},
		"empty client":   {DevicePatch{Client: strp("")}, ErrDeviceClientInvalid},
	} {
		if _, err := st.UpdateOwnDevice(ctx, ada, phone, tc.p); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
	if ok, err := st.UpdateOwnDevice(ctx, ada, phone, DevicePatch{Name: strp(strings.Repeat("x", MaxDeviceNameBytes))}); err != nil || !ok {
		t.Errorf("a name of exactly %d bytes = (%v, %v), want accepted", MaxDeviceNameBytes, ok, err)
	}
}

func lastSeen(t *testing.T, e Enrollment, st *Store) *time.Time {
	t.Helper()
	var at *time.Time
	if err := st.pool.QueryRow(t.Context(), `SELECT last_seen_at FROM devices WHERE id = $1`, e.DeviceID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// waitLastSeen blocks until every in-flight last_seen_at write has finished.
func waitLastSeen() { lastSeenWrites.wg.Wait() }

func forgetThrottle(id uuid.UUID) {
	lastSeenWrites.Lock()
	delete(lastSeenWrites.at, id)
	lastSeenWrites.Unlock()
}

// A burst of 100 authenticated requests writes once: after the first, the
// column is moved to a sentinel the next 99 would overwrite if any reached SQL.
func TestAuthenticateWritesLastSeenOnceForABurst(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	e := enrolled(ctx, t, st, pool, "ada")
	forgetThrottle(e.DeviceID)

	if lastSeen(t, e, st) != nil {
		t.Fatal("precondition: a freshly enrolled device has a last_seen_at")
	}
	if _, err := st.Authenticate(ctx, e.Access.Plaintext); err != nil {
		t.Fatal(err)
	}
	waitLastSeen()
	if lastSeen(t, e, st) == nil {
		t.Fatal("the first authenticated request did not write last_seen_at")
	}
	sentinel := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_seen_at = $2 WHERE id = $1`, e.DeviceID, sentinel); err != nil {
		t.Fatal(err)
	}
	for range 99 {
		if _, err := st.Authenticate(ctx, e.Access.Plaintext); err != nil {
			t.Fatal(err)
		}
	}
	waitLastSeen()
	if got := lastSeen(t, e, st); got == nil || !got.Equal(sentinel) {
		t.Errorf("last_seen_at = %v after the burst, want the sentinel %v — a later request wrote through the throttle", got, sentinel)
	}
}

// Without the in-process entry (a restart, a second replica) the UPDATE's own
// condition still holds the interval.
func TestLastSeenUpdateIsConditionalOnTheInterval(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	e := enrolled(ctx, t, st, pool, "ada")

	recent := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_seen_at = $2 WHERE id = $1`, e.DeviceID, recent); err != nil {
		t.Fatal(err)
	}
	forgetThrottle(e.DeviceID)
	if _, err := st.Authenticate(ctx, e.Access.Plaintext); err != nil {
		t.Fatal(err)
	}
	waitLastSeen()
	if got := lastSeen(t, e, st); got == nil || !got.Equal(recent) {
		t.Errorf("last_seen_at = %v, want %v unchanged inside the interval", got, recent)
	}

	old := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_seen_at = $2 WHERE id = $1`, e.DeviceID, old); err != nil {
		t.Fatal(err)
	}
	forgetThrottle(e.DeviceID)
	if _, err := st.Authenticate(ctx, e.Access.Plaintext); err != nil {
		t.Fatal(err)
	}
	waitLastSeen()
	if got := lastSeen(t, e, st); got == nil || !got.After(old) {
		t.Errorf("last_seen_at = %v, want advanced past %v", got, old)
	}
}

// A revoked device is refused by the authentication query, and its value never
// advances even when the throttle map holds nothing and the write is attempted.
func TestARevokedDeviceNeverAdvancesLastSeen(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	e := enrolled(ctx, t, st, pool, "ada")
	if _, err := st.RevokeDevice(ctx, e.DeviceID); err != nil {
		t.Fatal(err)
	}
	forgetThrottle(e.DeviceID)

	if _, err := st.Authenticate(ctx, e.Access.Plaintext); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a revoked device authenticates: %v", err)
	}
	forgetThrottle(e.DeviceID)
	st.touchDevice(ctx, e.DeviceID, time.Now())
	waitLastSeen()
	if got := lastSeen(t, e, st); got != nil {
		t.Errorf("a revoked device's last_seen_at advanced to %v", got)
	}
}

// A failed write is logged and never fails the request.
func TestALastSeenWriteFailureDoesNotFailAuthentication(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	e := enrolled(ctx, t, st, pool, "ada")
	forgetThrottle(e.DeviceID)
	if _, err := pool.Exec(ctx, `ALTER TABLE devices ADD CONSTRAINT no_seen CHECK (last_seen_at IS NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Authenticate(ctx, e.Access.Plaintext); err != nil {
		t.Errorf("a failed last-seen write failed the request: %v", err)
	}
	waitLastSeen()
	lastSeenWrites.Lock()
	_, kept := lastSeenWrites.at[e.DeviceID]
	lastSeenWrites.Unlock()
	if kept {
		t.Error("a failed write left its throttle entry, so the next request would not retry")
	}
}

// After a restart the stored value can still be inside the interval; the entry
// is rewound so the retry is a minute away rather than a full interval.
func TestARefusedLastSeenWriteRetriesSoonerThanTheInterval(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	e := enrolled(ctx, t, st, pool, "ada")
	recent := time.Now().Add(-4 * time.Minute).UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `UPDATE devices SET last_seen_at = $2 WHERE id = $1`, e.DeviceID, recent); err != nil {
		t.Fatal(err)
	}
	forgetThrottle(e.DeviceID)
	now := time.Now()
	st.touchDevice(ctx, e.DeviceID, now)
	waitLastSeen()

	lastSeenWrites.Lock()
	at := lastSeenWrites.at[e.DeviceID]
	lastSeenWrites.Unlock()
	if want := now.Add(-(LastSeenInterval - lastSeenRetryAfter)); !at.Equal(want) {
		t.Errorf("throttle entry = %v, want rewound to %v", at, want)
	}
}
