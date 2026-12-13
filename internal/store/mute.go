package store

// CANT-53 — muting one conversation for one member.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SetMuted sets whether user is notified about one conversation. A muted
// member is not woken (PushTokensForMessage) and every device of theirs reads
// Conversation.muted from its next /sync. Setting what is already set writes
// nothing. ErrNotAMember covers a conversation that does not exist too.
func (s *Store) SetMuted(ctx context.Context, conv, user uuid.UUID, muted bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: set muted: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var was bool
	err = tx.QueryRow(ctx, `
		SELECT muted FROM conversation_members
		 WHERE conversation_id = $1 AND user_id = $2
		   FOR UPDATE`, conv, user).Scan(&was)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("store: set muted: %w", ErrNotAMember)
	case err != nil:
		return fmt.Errorf("store: set muted: %w", err)
	case was == muted:
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE conversation_members SET muted = $3
		 WHERE conversation_id = $1 AND user_id = $2`, conv, user, muted); err != nil {
		return fmt.Errorf("store: set muted: %w", err)
	}
	// The member row is locked above and the counter is drawn last, the order
	// every writer of this table takes.
	if _, err := newMetadataBump().member(conv, user).apply(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: set muted: commit: %w", err)
	}
	return nil
}
