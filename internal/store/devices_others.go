package store

// CANT-395 — sign out everywhere else.

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RevokeOtherDevices revokes every live device of one account except the one
// that is asking, and returns how many it revoked.
//
// SCOPED LIKE RevokeOwnDevice: user_id is in the WHERE clause and comes from the
// credential, so nothing in a request can name another account. The device to
// keep is likewise the calling credential's own, never a request field.
//
// IT IS NOT THE OFFBOARD SWEEP. revokeCredentialsTx (offboard.go, CANT-134's)
// revokes a whole account, tokens and all, and supersedes its enrollment tokens.
// This writes devices.revoked_at and nothing else: the keeper's tokens are
// untouched, and no credential is created or redeemed. No enrollment token row
// is written either, so a pending invitation from the provisioning surface, or
// one the keeper minted, stays redeemable. One minted by a device revoked here
// does not: RedeemEnrollment refuses a revoked minter (CANT-366).
//
// THE USER ROW IS LOCKED FOR NO KEY UPDATE, IN A STATEMENT OF ITS OWN, BEFORE
// THE UPDATE (CANT-366). The UPDATE's snapshot is taken when it starts, so
// without this it would miss a device that an in-flight RedeemEnrollment has
// inserted and not committed, and "sign out everywhere else" would leave that
// one signed in. A redemption holds the row FOR SHARE, so this waits for it and
// the UPDATE that follows sees what it committed. Order: users → devices, as
// messages.go lists it.
//
// ONE TRANSACTION, ONE REVOCATION PER DEVICE. Each revoked device is published
// through publishRevocation on the same transaction, so a notification cannot
// exist without its cause, and CANT-30's severance closes each live socket.
//
// IDEMPOTENT by the revoked_at IS NULL guard: a repeat revokes and publishes
// nothing and returns 0. A caller with no device (a bot, uuid.Nil) gets 0 and
// touches nothing, because a bot has no devices to keep or revoke.
func (s *Store) RevokeOtherDevices(ctx context.Context, userID, keepDeviceID uuid.UUID) (int64, error) {
	if keepDeviceID == uuid.Nil {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// A statement of its own, and it must stay one: folded into the UPDATE, the
	// snapshot would be older than the wait. An unknown account matches no row
	// here and no device below.
	if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID); err != nil {
		return 0, fmt.Errorf("store: revoke other devices: lock user: %w", err)
	}

	rows, err := tx.Query(ctx, `
		UPDATE devices SET revoked_at = now()
		 WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL
		 RETURNING id`, userID, keepDeviceID)
	if err != nil {
		return 0, fmt.Errorf("store: revoke other devices: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, fmt.Errorf("store: revoke other devices: collect: %w", err)
	}

	for _, id := range ids {
		if err := publishRevocation(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("store: commit: %w", err)
	}
	s.logger.InfoContext(ctx, "other devices revoked by their owner",
		"user_id", userID, "kept_device_id", keepDeviceID, "revoked", len(ids))
	return int64(len(ids)), nil
}
