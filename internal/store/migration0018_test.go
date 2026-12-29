package store

// CANT-427 — migration 0018: enrollment_tokens.minted_by_device.

import "testing"

// Up adds a nullable column that every existing row reads as NULL. Down drops
// it, and first supersedes a pending self-minted token: without the column
// nothing could tell it from an invitation, so it would redeem although its
// minter had been revoked.
func TestMigration0018AppliesAndReverses(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	m := newMinted(ctx, t, st, "ada@example.com")
	invited := newMinted(ctx, t, st, "theo@example.com")
	if _, err := st.EnsurePerson(ctx, invited.email, "Theo"); err != nil {
		t.Fatal(err)
	}

	if err := MigrateDown(ctx, pool, migrationsAfter(t, "0017")); err != nil {
		t.Fatalf("0018 down: %v", err)
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'enrollment_tokens' AND column_name = 'minted_by_device'`); n != 0 {
		t.Fatal("0018 down left the column behind")
	}
	live := `SELECT count(*) FROM enrollment_tokens
		WHERE user_id = $1 AND redeemed_at IS NULL AND superseded_at IS NULL`
	if n := countRows(ctx, t, pool, live, m.user); n != 0 {
		t.Errorf("%d self-minted tokens survived the down migration, want 0", n)
	}
	if n := countRows(ctx, t, pool, live, invited.user); n != 1 {
		t.Errorf("%d pending invitations after the down migration, want 1", n)
	}

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("0018 up again: %v", err)
	}
	if n := countRows(ctx, t, pool,
		`SELECT count(*) FROM enrollment_tokens WHERE minted_by_device IS NOT NULL`); n != 0 {
		t.Errorf("%d rows read a minter after down and up, want 0", n)
	}
}
