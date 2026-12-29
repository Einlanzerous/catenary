package store

// CANT-427 — a signed-in person mints an enrollment token for their own next
// device, and a redemption refuses when the device that minted it is revoked.
//
// EVERY RACE HERE IS FORCED, NOT TIMED. A test-only trigger parks one real
// writer mid-transaction on an advisory lock the test holds, the other call is
// started and watched BLOCKING in pg_stat_activity, and only then is the first
// released. So both commit orders are driven over the code itself, and a lock
// that goes missing shows up as a call that did not wait.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------------------------------------------------------------------------
// Forcing a schedule

// pending is a call running on its own goroutine.
type pending struct {
	done chan struct{}
	err  error
}

func start(f func() error) *pending {
	p := &pending{done: make(chan struct{})}
	go func() {
		defer close(p.done)
		p.err = f()
	}()
	return p
}

func (p *pending) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(20 * time.Second):
		t.Fatal("the call never returned")
		return nil
	}
}

// awaitLockWaiters waits until n sessions of this database are waiting on a
// lock, and fails at once if `newest` returns instead of being one of them.
func awaitLockWaiters(ctx context.Context, t *testing.T, pool *pgxpool.Pool, n int, newest *pending) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-newest.done:
			t.Fatalf("the call returned (%v) where it had to wait on a lock", newest.err)
		default:
		}
		var waiting int
		mustScan(t, pool.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			 WHERE datname = current_database() AND wait_event_type = 'Lock'`), &waiting)
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d sessions waiting on a lock, want %d", waiting, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Where a writer is parked. Each names a statement only one side of a pairing
// runs, so the other side never meets the gate.
const (
	// A redemption, after it has inserted the device and before it commits.
	gateRedemption = `AFTER UPDATE ON enrollment_tokens FOR EACH ROW
		WHEN (OLD.redeemed_at IS NULL AND NEW.redeemed_at IS NOT NULL)`
	// Any revocation writer, after it has revoked a device and before it commits.
	gateRevocation = `AFTER UPDATE ON devices FOR EACH ROW
		WHEN (OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL)`
	// A mint or an invite, after it has inserted its token and before it commits.
	gateIssue = `AFTER INSERT ON enrollment_tokens FOR EACH ROW`
)

// gate parks every transaction that reaches `where` until release is called.
func gate(ctx context.Context, t *testing.T, pool *pgxpool.Pool, where string) (release func()) {
	t.Helper()
	// A connection of its own: the advisory lock belongs to the session, and
	// closing it is what guarantees release when a test fails half way.
	holder, err := pgx.Connect(ctx, testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(427001)`); err != nil {
		t.Fatal(err)
	}
	table := strings.Fields(strings.SplitAfter(where, " ON ")[1])[0]
	if _, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION test_gate() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN PERFORM pg_advisory_xact_lock(427001); RETURN NULL; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TRIGGER test_gate `+where+` EXECUTE FUNCTION test_gate()`); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() { _ = holder.Close(context.Background()) })
	}
	t.Cleanup(func() {
		release()
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cctx, `DROP TRIGGER IF EXISTS test_gate ON `+table)
		_, _ = pool.Exec(cctx, `DROP FUNCTION IF EXISTS test_gate()`)
	})
	return release
}

// ---------------------------------------------------------------------------
// The fixture and the five writers

// minted is one person with two devices and a token the first of them minted.
type minted struct {
	user          uuid.UUID
	email         string
	minter, other Enrollment
	token         IssuedToken
}

func callerOf(e Enrollment) Caller {
	return Caller{UserID: e.UserID, DeviceID: e.DeviceID, Kind: "person"}
}

func newMinted(ctx context.Context, t *testing.T, st *Store, email string) minted {
	t.Helper()
	m := minted{email: email}
	enroll := func(name string) Enrollment {
		ep, err := st.EnsurePerson(ctx, email, "Ada")
		if err != nil {
			t.Fatalf("fixture: ensure: %v", err)
		}
		e, err := st.RedeemEnrollment(ctx, ep.Token.Plaintext, name)
		if err != nil {
			t.Fatalf("fixture: redeem: %v", err)
		}
		return e
	}
	m.minter, m.other = enroll("minter"), enroll("other")
	m.user = m.minter.UserID
	var err error
	if m.token, err = st.MintDeviceEnrollment(ctx, callerOf(m.minter)); err != nil {
		t.Fatalf("fixture: mint: %v", err)
	}
	return m
}

type revoker struct {
	name string
	run  func(ctx context.Context, st *Store, m minted) error
	// sweeps is whether this writer revokes by account, so that it must also
	// reach a device that enrolled just ahead of it.
	sweeps bool
}

func familyOf(ctx context.Context, st *Store, device uuid.UUID) (family uuid.UUID, err error) {
	err = st.pool.QueryRow(ctx,
		`SELECT family_id FROM refresh_tokens WHERE device_id = $1 LIMIT 1`, device).Scan(&family)
	return family, err
}

// revokers is every way a device that minted a token can be revoked.
var revokers = []revoker{
	{name: "own revoke", run: func(ctx context.Context, st *Store, m minted) error {
		_, err := st.RevokeOwnDevice(ctx, m.user, m.minter.DeviceID)
		return err
	}},
	{name: "admin revoke", run: func(ctx context.Context, st *Store, m minted) error {
		_, err := st.RevokeDevice(ctx, m.minter.DeviceID)
		return err
	}},
	{name: "reuse detection", run: func(ctx context.Context, st *Store, m minted) error {
		family, err := familyOf(ctx, st, m.minter.DeviceID)
		if err != nil {
			return err
		}
		// Returns nothing; it logs its own failure, and the assertions after
		// each use of it read the device row.
		st.invalidateFamily(ctx, family, m.minter.DeviceID, m.user, "test")
		return nil
	}},
	{name: "revoke others", sweeps: true, run: func(ctx context.Context, st *Store, m minted) error {
		_, err := st.RevokeOtherDevices(ctx, m.user, m.other.DeviceID)
		return err
	}},
	{name: "offboard", sweeps: true, run: func(ctx context.Context, st *Store, m minted) error {
		_, err := st.DeactivateUser(ctx, m.user)
		return err
	}},
}

func deviceRevoked(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id uuid.UUID) bool {
	t.Helper()
	var revoked *time.Time
	mustScan(t, pool.QueryRow(ctx, `SELECT revoked_at FROM devices WHERE id = $1`, id), &revoked)
	return revoked != nil
}

func deviceCount(ctx context.Context, t *testing.T, pool *pgxpool.Pool, user uuid.UUID) int {
	t.Helper()
	return countRows(ctx, t, pool, `SELECT count(*) FROM devices WHERE user_id = $1`, user)
}

func redeemable(ctx context.Context, t *testing.T, pool *pgxpool.Pool, user uuid.UUID) int {
	t.Helper()
	return countRows(ctx, t, pool, `SELECT count(*) FROM enrollment_tokens
		WHERE user_id = $1 AND redeemed_at IS NULL AND superseded_at IS NULL AND expires_at > now()`, user)
}

// enrollmentRows is every column of one person's token rows, so "wrote and
// superseded nothing" is a comparison rather than a count.
func enrollmentRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
	t.Helper()
	var s string
	mustScan(t, pool.QueryRow(ctx, `
		SELECT coalesce(string_agg(e::text, E'\n' ORDER BY e.id), '')
		  FROM enrollment_tokens e WHERE user_id = $1`, user), &s)
	return s
}

// ---------------------------------------------------------------------------
// Minting

func TestAMintedTokenEnrollsTheCallerAndTheNewDeviceSaysWhoAddedIt(t *testing.T) {
	ctx, pool := freshDB(t)
	logger, buf := captureLogger()
	st := New(pool, DefaultLimits(), logger)
	m := newMinted(ctx, t, st, "ada@example.com")

	added, err := st.RedeemEnrollment(ctx, m.token.Plaintext, "added")
	if err != nil {
		t.Fatalf("redeem a minted token: %v", err)
	}
	if added.UserID != m.user {
		t.Errorf("the minted token enrolled user %s, want the caller %s", added.UserID, m.user)
	}

	rows, err := st.DevicesFor(ctx, m.user)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("%d devices, want 3", len(rows))
	}
	for _, d := range rows {
		switch {
		case d.ID == added.DeviceID:
			if d.AddedBy == nil || *d.AddedBy != m.minter.DeviceID {
				t.Errorf("added device: added_by = %v, want %s", d.AddedBy, m.minter.DeviceID)
			}
		case d.AddedBy != nil:
			t.Errorf("device %q was enrolled by invitation and reports added_by %s", d.Name, *d.AddedBy)
		}
	}

	var mintedLine, enrolledLine bool
	for _, l := range logLines(t, buf) {
		switch {
		case l["msg"] == "enrollment token minted":
			mintedLine = l["minted_by_device"] == m.minter.DeviceID.String() && l["token_id"] != nil
		case l["msg"] == "device enrolled" && l["device_id"] == added.DeviceID.String():
			enrolledLine = l["minted_by_device"] == m.minter.DeviceID.String()
		}
		for k, v := range l {
			if s, ok := v.(string); ok && strings.Contains(s, m.token.Plaintext) {
				t.Errorf("the minted token reached the log in field %q", k)
			}
		}
	}
	if !mintedLine || !enrolledLine {
		t.Errorf("mint line with ids: %v; enrolled line naming the minter: %v", mintedLine, enrolledLine)
	}
}

func TestASelfMintedTokenLivesTenMinutesAndAnInvitationSevenDays(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	if SelfEnrollmentTokenLifetime != 10*time.Minute || EnrollmentTokenLifetime != 7*24*time.Hour {
		t.Fatalf("lifetimes are %s and %s, want 10m and 7d", SelfEnrollmentTokenLifetime, EnrollmentTokenLifetime)
	}
	lifetimeOfLive := func(user uuid.UUID) time.Duration {
		var seconds float64
		mustScan(t, pool.QueryRow(ctx, `SELECT extract(epoch FROM expires_at - issued_at)::float8
			FROM enrollment_tokens WHERE user_id = $1 AND redeemed_at IS NULL AND superseded_at IS NULL`, user),
			&seconds)
		// issued_at is the database's clock and expires_at this process's.
		return time.Duration(seconds * float64(time.Second)).Round(time.Minute)
	}
	m := newMinted(ctx, t, st, "ada@example.com")
	if got := lifetimeOfLive(m.user); got != SelfEnrollmentTokenLifetime {
		t.Errorf("a self-minted token lives %s, want %s", got, SelfEnrollmentTokenLifetime)
	}
	if _, err := st.EnsurePerson(ctx, m.email, "Ada"); err != nil {
		t.Fatal(err)
	}
	if got := lifetimeOfLive(m.user); got != EnrollmentTokenLifetime {
		t.Errorf("an invitation lives %s, want %s", got, EnrollmentTokenLifetime)
	}
	if _, err := st.MintDeviceEnrollment(ctx, callerOf(m.minter)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE enrollment_tokens SET expires_at = now() - interval '1 second'
		WHERE user_id = $1 AND redeemed_at IS NULL AND superseded_at IS NULL`, m.user); err != nil {
		t.Fatal(err)
	}
	if n := redeemable(ctx, t, pool, m.user); n != 0 {
		t.Fatalf("%d redeemable after expiry", n)
	}
}

func TestMintRefusesABotADeactivatedPersonAndARevokedDeviceAndWritesNothing(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	m := newMinted(ctx, t, st, "ada@example.com")
	stranger := newMinted(ctx, t, st, "theo@example.com")

	bot, err := st.CreateBot(ctx, "argosy", "Argosy")
	if err != nil {
		t.Fatal(err)
	}

	refused := func(what string, c Caller, want error) {
		t.Helper()
		before := enrollmentRows(ctx, t, pool, c.UserID)
		issued, err := st.MintDeviceEnrollment(ctx, c)
		if !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", what, err, want)
		}
		if issued.Plaintext != "" {
			t.Errorf("%s: a token was returned with the refusal", what)
		}
		if after := enrollmentRows(ctx, t, pool, c.UserID); after != before {
			t.Errorf("%s: the refusal wrote or superseded a token row", what)
		}
	}

	refused("a bot", Caller{UserID: bot, Kind: "bot"}, ErrBotCannotEnroll)
	// The kind is read from the row, not believed from the Caller.
	refused("a bot claiming to be a person", Caller{UserID: bot, DeviceID: m.minter.DeviceID, Kind: "person"},
		ErrBotCannotEnroll)
	refused("no device", Caller{UserID: m.user, Kind: "person"}, ErrUnauthorized)
	refused("another account's device",
		Caller{UserID: m.user, DeviceID: stranger.minter.DeviceID, Kind: "person"}, ErrUnauthorized)

	caller, err := st.Authenticate(ctx, m.minter.Access.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	lastSeenWrites.wg.Wait()
	if _, err := st.RevokeOwnDevice(ctx, m.user, m.minter.DeviceID); err != nil {
		t.Fatal(err)
	}
	refused("revoked after authentication", caller, ErrUnauthorized)

	if _, err := st.DeactivateUser(ctx, m.user); err != nil {
		t.Fatal(err)
	}
	refused("deactivated after authentication", callerOf(m.other), ErrUnauthorized)
}

// A revocation that is in flight when the mint arrives: the mint waits and is
// refused.
func TestAMintWaitsBehindItsDevicesRevocationAndIsRefused(t *testing.T) {
	for _, w := range revokers {
		t.Run(w.name, func(t *testing.T) {
			ctx, pool := freshDB(t)
			st := New(pool, DefaultLimits(), discardLogger())
			m := newMinted(ctx, t, st, "ada@example.com")
			release := gate(ctx, t, pool, gateRevocation)

			revoke := start(func() error { return w.run(ctx, st, m) })
			awaitLockWaiters(ctx, t, pool, 1, revoke)
			mint := start(func() error {
				_, err := st.MintDeviceEnrollment(ctx, callerOf(m.minter))
				return err
			})
			awaitLockWaiters(ctx, t, pool, 2, mint)
			release()

			if err := revoke.wait(t); err != nil {
				t.Fatalf("revoke: %v", err)
			}
			if err := mint.wait(t); !errors.Is(err, ErrUnauthorized) {
				t.Errorf("a mint behind its device's revocation answered %v, want ErrUnauthorized", err)
			}
			if n := countRows(ctx, t, pool,
				`SELECT count(*) FROM enrollment_tokens WHERE user_id = $1`, m.user); n != 3 {
				t.Errorf("%d token rows, want the fixture's 3 — the refused mint wrote one", n)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// One redeemable token

func TestASecondMintSupersedesTheFirstAndAnInvitationSupersedesAMint(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	m := newMinted(ctx, t, st, "ada@example.com")

	second, err := st.MintDeviceEnrollment(ctx, callerOf(m.minter))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RedeemEnrollment(ctx, m.token.Plaintext, "x"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("the superseded mint redeems: %v", err)
	}
	if n := redeemable(ctx, t, pool, m.user); n != 1 {
		t.Errorf("%d redeemable tokens, want 1", n)
	}
	if _, err := st.EnsurePerson(ctx, m.email, "Ada"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RedeemEnrollment(ctx, second.Plaintext, "x"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("a mint superseded by an invitation redeems: %v", err)
	}
}

func TestConcurrentIssuesLeaveExactlyOneRedeemableTokenAndNeitherFails(t *testing.T) {
	mint := func(ctx context.Context, st *Store, m minted) error {
		_, err := st.MintDeviceEnrollment(ctx, callerOf(m.minter))
		return err
	}
	otherMint := func(ctx context.Context, st *Store, m minted) error {
		_, err := st.MintDeviceEnrollment(ctx, callerOf(m.other))
		return err
	}
	invite := func(ctx context.Context, st *Store, m minted) error {
		_, err := st.EnsurePerson(ctx, m.email, "Ada")
		return err
	}
	for _, tc := range []struct {
		name          string
		first, second func(context.Context, *Store, minted) error
	}{
		{"two mints", mint, otherMint},
		{"a mint, then POST /accounts", mint, invite},
		{"POST /accounts, then a mint", invite, mint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, pool := freshDB(t)
			st := New(pool, DefaultLimits(), discardLogger())
			m := newMinted(ctx, t, st, "ada@example.com")
			release := gate(ctx, t, pool, gateIssue)

			first := start(func() error { return tc.first(ctx, st, m) })
			awaitLockWaiters(ctx, t, pool, 1, first)
			second := start(func() error { return tc.second(ctx, st, m) })
			awaitLockWaiters(ctx, t, pool, 2, second)
			release()

			if err := first.wait(t); err != nil {
				t.Errorf("first: %v", err)
			}
			if err := second.wait(t); err != nil {
				t.Errorf("second: %v", err)
			}
			if n := redeemable(ctx, t, pool, m.user); n != 1 {
				t.Errorf("%d redeemable tokens, want exactly 1", n)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// A dead minter

func TestATokenWhoseMinterWasRevokedIsRefusedLikeAnExpiredOne(t *testing.T) {
	for _, w := range revokers {
		t.Run(w.name, func(t *testing.T) {
			ctx, pool := freshDB(t)
			logger, buf := captureLogger()
			st := New(pool, DefaultLimits(), logger)
			m := newMinted(ctx, t, st, "ada@example.com")
			if err := w.run(ctx, st, m); err != nil {
				t.Fatalf("revoke: %v", err)
			}
			if !deviceRevoked(ctx, t, pool, m.minter.DeviceID) {
				t.Fatal("the writer did not revoke the minter, so this proves nothing")
			}
			devices := deviceCount(ctx, t, pool, m.user)
			mark := len(logLines(t, buf))

			_, err := st.RedeemEnrollment(ctx, m.token.Plaintext, "too late")
			// The same value an expired token returns, not merely one wrapping it.
			if err != ErrUnauthorized {
				t.Errorf("err = %v, want ErrUnauthorized", err)
			}
			if n := deviceCount(ctx, t, pool, m.user); n != devices {
				t.Errorf("%d devices, want %d — the refused redemption made one", n, devices)
			}
			// The offboard also supersedes the token, which is the reason it
			// reports; every other writer leaves the row alone.
			want := "minting device revoked"
			if w.name == "offboard" {
				want = "superseded"
			}
			var reason any
			for _, l := range logLines(t, buf)[mark:] {
				if l["msg"] == "enrollment refused" {
					reason = l["reason"]
				}
			}
			if reason != want {
				t.Errorf("refusal reason = %v, want %q", reason, want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Both commit orders

// The revocation first: the redemption waits for it and creates no device.
func TestARedemptionWaitsBehindItsMintersRevocationAndCreatesNoDevice(t *testing.T) {
	for _, w := range revokers {
		t.Run(w.name, func(t *testing.T) {
			ctx, pool := freshDB(t)
			st := New(pool, DefaultLimits(), discardLogger())
			m := newMinted(ctx, t, st, "ada@example.com")
			release := gate(ctx, t, pool, gateRevocation)

			revoke := start(func() error { return w.run(ctx, st, m) })
			awaitLockWaiters(ctx, t, pool, 1, revoke)
			redeem := start(func() error {
				_, err := st.RedeemEnrollment(ctx, m.token.Plaintext, "racing")
				return err
			})
			awaitLockWaiters(ctx, t, pool, 2, redeem)
			release()

			if err := revoke.wait(t); err != nil {
				t.Fatalf("revoke: %v", err)
			}
			if err := redeem.wait(t); !errors.Is(err, ErrUnauthorized) {
				t.Errorf("redeem = %v, want ErrUnauthorized", err)
			}
			if n := deviceCount(ctx, t, pool, m.user); n != 2 {
				t.Errorf("%d devices, want the fixture's 2", n)
			}
		})
	}
}

// The redemption first: a writer that sweeps the account revokes the new device
// too, and a single-device revocation of the minter leaves it live (NO CASCADE).
func TestARedemptionThatCommitsFirstIsSweptByRevokeOthersAndOffboardAndKeptOtherwise(t *testing.T) {
	// Revoke-others with the minter as keeper touches no row the redemption
	// holds but the user's, so it is the one case only the user lock decides.
	keepingTheMinter := revoker{name: "revoke others, keeping the minter", sweeps: true,
		run: func(ctx context.Context, st *Store, m minted) error {
			_, err := st.RevokeOtherDevices(ctx, m.user, m.minter.DeviceID)
			return err
		}}
	for _, w := range append([]revoker{keepingTheMinter}, revokers...) {
		t.Run(w.name, func(t *testing.T) {
			ctx, pool := freshDB(t)
			st := New(pool, DefaultLimits(), discardLogger())
			m := newMinted(ctx, t, st, "ada@example.com")
			release := gate(ctx, t, pool, gateRedemption)

			var added Enrollment
			redeem := start(func() (err error) {
				added, err = st.RedeemEnrollment(ctx, m.token.Plaintext, "racing")
				return err
			})
			awaitLockWaiters(ctx, t, pool, 1, redeem)
			revoke := start(func() error { return w.run(ctx, st, m) })
			awaitLockWaiters(ctx, t, pool, 2, revoke)
			release()

			if err := redeem.wait(t); err != nil {
				t.Fatalf("redeem: %v", err)
			}
			if err := revoke.wait(t); err != nil {
				t.Fatalf("revoke: %v", err)
			}
			if got := deviceRevoked(ctx, t, pool, added.DeviceID); got != w.sweeps {
				t.Errorf("the device enrolled just ahead is revoked = %v, want %v", got, w.sweeps)
			}
		})
	}
}

// A redemption of a pending invitation while an offboard is between its devices
// write and its supersede: it waits, and is refused.
func TestARedemptionWaitsForAnOffboardThatHasNotReachedItsToken(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	f := newOffboarded(ctx, t, st)

	var redeem *pending
	st.offboardPause = func() {
		redeem = start(func() error {
			_, err := st.RedeemEnrollment(ctx, f.Pending.Plaintext, "mid-offboard")
			return err
		})
		awaitLockWaiters(ctx, t, pool, 1, redeem)
	}
	_, err := st.DeactivateUser(ctx, f.UserID)
	st.offboardPause = nil
	if err != nil {
		t.Fatalf("offboard: %v", err)
	}
	if err := redeem.wait(t); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("redeem = %v, want ErrUnauthorized", err)
	}
	if n := deviceCount(ctx, t, pool, f.UserID); n != 2 {
		t.Errorf("%d devices, want the fixture's 2", n)
	}
}

// ---------------------------------------------------------------------------
// Everything at once

// TestEveryPathThatLocksAPersonRunsAgainstEveryOtherWithoutDeadlock is the
// check on the lock order as a whole: redemption, mint, all five revocation
// writers and both halves of EnsurePerson, released together on one person who
// shares a room. Any outcome order is legal; a deadlock, a lock timeout or any
// error that is not a refusal is not.
func TestEveryPathThatLocksAPersonRunsAgainstEveryOtherWithoutDeadlock(t *testing.T) {
	ctx, pool := freshDB(t)
	logger, buf := captureLogger()
	st := New(pool, DefaultLimits(), logger)
	theo := mkUser(ctx, t, pool, "theo")

	// freshDB's context is for one test's worth of calls; this is many rounds.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	for n := range 25 {
		email := "p" + uuid.NewString()[:8] + "@example.com"
		m := newMinted(ctx, t, st, email)
		mkGroup(ctx, t, pool, "room-"+uuid.NewString()[:8], m.user, theo)

		calls := map[string]func() error{
			"redeem": func() error {
				_, err := st.RedeemEnrollment(ctx, m.token.Plaintext, "storm")
				return err
			},
			"mint from the minter": func() error {
				_, err := st.MintDeviceEnrollment(ctx, callerOf(m.minter))
				return err
			},
			"mint from the other": func() error {
				_, err := st.MintDeviceEnrollment(ctx, callerOf(m.other))
				return err
			},
			"ensure": func() error {
				_, err := st.EnsurePerson(ctx, email, "Ada")
				return err
			},
		}
		for _, w := range revokers {
			calls[w.name] = func() error { return w.run(ctx, st, m) }
		}
		// Half the rounds leave the offboard out, so the rest of the set is
		// also raced on an account that stays active.
		if n%2 == 1 {
			delete(calls, "offboard")
		}

		gun := make(chan struct{})
		running := map[string]*pending{}
		for name, call := range calls {
			running[name] = start(func() error { <-gun; return call() })
		}
		close(gun)
		for name, p := range running {
			if err := p.wait(t); err != nil && !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("round %d: %s: %v", n, name, err)
			}
		}
		if live := redeemable(ctx, t, pool, m.user); live > 1 {
			t.Fatalf("round %d: %d redeemable tokens", n, live)
		}
	}
	if strings.Contains(buf.String(), "family invalidation failed") {
		t.Errorf("an invalidation failed during the race; it only logs, so read the log:\n%s", buf.String())
	}
}
