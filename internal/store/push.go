package store

// CANT-51 — the per-device push token registry.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MaxPushTokenBytes bounds a registration token. The same number as 0017's
// CHECK, refused here first so an over-long one is a 400.
const MaxPushTokenBytes = 4096

// ErrPushTokenInvalid is an empty or over-long token.
var ErrPushTokenInvalid = errors.New("store: push token must be 1 to 4096 bytes")

// PushTarget is one device a wake can be sent to. Token is never logged.
type PushTarget struct {
	DeviceID uuid.UUID
	Token    string
}

// SetPushToken records the token the calling device is woken on, replacing
// whatever it had. false with no error means the device is not the caller's, is
// unknown or is revoked, and nothing was written.
//
// A TOKEN NAMES ONE INSTALL, so the newest registration takes it over from any
// other device: the row a re-enrollment left behind stops being addressed.
func (s *Store) SetPushToken(ctx context.Context, userID, deviceID uuid.UUID, token string) (bool, error) {
	if token == "" || len(token) > MaxPushTokenBytes {
		return false, ErrPushTokenInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The ownership and liveness read comes first, so a caller that may not
	// register cannot take a token away from a device that may.
	var live uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT id FROM devices
		 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
		   FOR NO KEY UPDATE`, deviceID, userID).Scan(&live)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: set push token: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM push_tokens WHERE token = $1 AND device_id <> $2`, token, deviceID); err != nil {
		return false, fmt.Errorf("store: set push token: take over: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO push_tokens (device_id, token) VALUES ($1, $2)
		ON CONFLICT (device_id) DO UPDATE SET token = EXCLUDED.token, updated_at = now()`,
		deviceID, token); err != nil {
		return false, fmt.Errorf("store: set push token: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit: %w", err)
	}
	return true, nil
}

// ClearPushToken removes the calling device's registration. Removing one that
// is not there is success.
func (s *Store) ClearPushToken(ctx context.Context, userID, deviceID uuid.UUID) error {
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM push_tokens p USING devices d
		 WHERE p.device_id = $1 AND d.id = p.device_id AND d.user_id = $2`, deviceID, userID); err != nil {
		return fmt.Errorf("store: clear push token: %w", err)
	}
	return nil
}

// ForgetPushToken removes a token the push service says no install holds any
// more. By value, so a device that has since registered a new one keeps it.
func (s *Store) ForgetPushToken(ctx context.Context, token string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM push_tokens WHERE token = $1`, token); err != nil {
		return fmt.Errorf("store: forget push token: %w", err)
	}
	return nil
}

// PushTargetsForHandle lists the devices a person can be woken on.
//
// A REVOKED DEVICE OR A DEACTIVATED ACCOUNT IS NOT IN THE ANSWER, whatever it
// registered. This predicate, on every read that addresses a wake, is what
// makes a revoked device stop receiving.
func (s *Store) PushTargetsForHandle(ctx context.Context, handle string) ([]PushTarget, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, p.token
		  FROM users u
		  JOIN devices d ON d.user_id = u.id AND d.revoked_at IS NULL
		  JOIN push_tokens p ON p.device_id = d.id
		 WHERE u.handle = $1 AND u.deactivated_at IS NULL
		 ORDER BY d.created_at, d.id`, handle)
	if err != nil {
		return nil, fmt.Errorf("store: push targets: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[PushTarget])
	if err != nil {
		return nil, fmt.Errorf("store: push targets: collect: %w", err)
	}
	return out, nil
}

// PushTokensForMessage lists who to wake for one new message (CANT-52): every
// live device of every member except the author, leaving out a member who muted
// the conversation and a deactivated account. An edit or a delete notifies on
// the same channel and wakes nobody: there is nothing new to announce.
func (s *Store) PushTokensForMessage(ctx context.Context, conversationID uuid.UUID, seq int64) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.token
		  FROM messages m
		  JOIN conversation_members cm ON cm.conversation_id = m.conversation_id
		       AND cm.user_id <> m.author_id AND NOT cm.muted
		  JOIN users u ON u.id = cm.user_id AND u.deactivated_at IS NULL
		  JOIN devices d ON d.user_id = u.id AND d.revoked_at IS NULL
		  JOIN push_tokens p ON p.device_id = d.id
		 WHERE m.conversation_id = $1 AND m.seq = $2 AND m.edited_at IS NULL AND NOT m.deleted`,
		conversationID, seq)
	if err != nil {
		return nil, fmt.Errorf("store: push tokens for message: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store: push tokens for message: collect: %w", err)
	}
	return out, nil
}
