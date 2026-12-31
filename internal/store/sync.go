package store

// CANT-20 — the reconnect and catch-up read.
//
// Deliberately NOT the steady state: a connected client gets full frames over
// the socket rather than a ping that sends it back to fetch. Degrading the
// socket into a notification doubles latency for every message.
//
// Everything here is a READ. Nothing in this file draws an ordinal, writes a
// row or takes a lock beyond the snapshot its transaction already has.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SyncPage is one page of the log as one reader may see it.
type SyncPage struct {
	// Messages ascending by log_seq. The ordering is normative: a client
	// applies the page as a stream and may stop anywhere without leaving a
	// hole behind its cursor.
	Messages []MessageRow

	// Attachments and ReplySources are keyed by the message they belong to, so
	// the mapper can be handed one message's rows without a second query.
	Attachments  map[uuid.UUID][]AttachmentRow
	ReplySources map[uuid.UUID]ReplySource

	// ReadBy is how many members have read each message — the numerator in the
	// canvas's `READ 5/7`, counting the SAME POPULATION MemberCount does:
	// ACTIVE members, the author included when the author is one of them
	// (CANT-135 ruling 1). Every message on the page has a key, because a
	// message is on a page at all only for a member of its room, and the author
	// counts unless they have been deactivated. CANT-26 owns the query; see
	// readstate.go's activeMemberExpr, which is where the reasoning for both the
	// author clause and the predicate lives.
	ReadBy map[uuid.UUID]int64

	Conversations []ConversationRow
	Users         []UserRow

	// HighWater is the cursor the client sends next, and it is NOT the highest
	// log_seq in Messages.
	//
	// The wire is explicit: "always the caller's new high-water mark — not the
	// server's head, which may be further along when has_more is true", and
	// "deriving this client-side by maxing over messages is wrong the moment a
	// page contains no messages the client can see". Both halves matter and
	// they pull opposite ways:
	//
	//   has_more  → the last message actually returned. Nothing beyond it was
	//               scanned, so claiming more would skip whatever sits between.
	//   caught up → the server's head at read time. Everything up to it WAS
	//               scanned, including rows this reader cannot see, and a
	//               cursor that stopped at the last visible message would
	//               re-scan those gaps on every call forever.
	HighWater int64

	// HasMore reports whether the page hit its limit with visible messages
	// still behind it, bounded by the head this page was read against.
	HasMore bool
}

// ConversationRow is a conversation as one reader sees it: the stored columns
// plus the three things that are per-reader or counted rather than stored.
type ConversationRow struct {
	ID            uuid.UUID
	Kind          string
	Name          *string
	LastSeq       int64
	RetentionDays *int32
	Muted         bool
	MemberCount   int64

	// ReadSeq is this member's own read_seq, carried rather than reconstructed.
	//
	// The composition root used to invert FirstUnreadSeq back into it, and that
	// inversion is LOSSY in exactly one direction: when every seq between
	// read_seq and first_unread is the viewer's OWN, first_unread is NULL and
	// `*FirstUnreadSeq - 1` overstates what they have read. The column is right
	// here in the join; there is no reason to derive it back.
	ReadSeq int64

	// FirstUnreadSeq is nil when the reader is fully caught up.
	//
	// 0005_read_seq_derivation: the first seq above this member's read_seq that
	// the VIEWER DID NOT AUTHOR. The author filter is what keeps your own
	// messages out of your own unread count, and it is why nothing writes
	// read_seq on a send.
	FirstUnreadSeq *int64

	// OtherMemberName is the display name a DIRECT conversation shows this
	// reader, because a direct has no stored name — 0002 declines to store one
	// precisely because the rail shows the other member, which is per reader
	// and cannot live in one column.
	OtherMemberName *string

	// OtherMemberID is CANT-141's: the same DIRECT-only resolution as
	// OtherMemberName, one column over in the same otherMemberJoin row, so the
	// two can never disagree about which member they mean.
	OtherMemberID *uuid.UUID
}

// UserRow is a user as served. `initials` is derived at serve time and is not
// here, because storing it would be a second source of truth that goes stale on
// a rename.
type UserRow struct {
	ID          uuid.UUID
	DisplayName string

	// Deactivated is `deactivated_at IS NOT NULL`, and the MOMENT is deliberately
	// not carried (CANT-135 ruling 2). The wire says whether the account can still
	// reach this service, which is what lets a client grey the author of an old
	// message or tell someone the other half of their direct conversation cannot
	// read what they are typing. When it happened is an operator's question, and
	// putting a timestamp on the wire would answer it for every member of every
	// room the person is in.
	//
	// A BOOL HERE AND A BOOL ON THE WIRE, both false for an active account, and
	// the wire field is ABSENT rather than false — wireview.User is where that
	// distinction is made, because it is the wire's rule and not the store's.
	Deactivated bool

	// Bot is `users.kind = 'bot'` (CANT-76). A bool for the same reason
	// Deactivated is: the wire says `bot` or says nothing, and wireview.User is
	// where that is decided. users.kind is CHECKed to person or bot, so there is
	// no third value to lose here; a future kind widens this to a string.
	Bot bool
}

// DefaultSyncLimit is the page size when the caller names none.
const DefaultSyncLimit = 200

// MaxSyncLimit bounds what a caller may ask for. A page is assembled in memory
// and fans out to attachments, conversations and users, so an unbounded limit
// is an unbounded read on a shared Postgres.
const MaxSyncLimit = 500

// Sync reads one page of the log for viewer, after the given cursor.
//
// ONE TRANSACTION, and the head is read FIRST. The page is then bounded by that
// head rather than by "now", so HighWater cannot claim a position the page did
// not actually scan — a message committing between the two reads belongs to the
// next page, not to this one's cursor.
func (s *Store) Sync(ctx context.Context, viewer uuid.UUID, after int64, limit int) (SyncPage, error) {
	if limit <= 0 {
		limit = DefaultSyncLimit
	}
	if limit > MaxSyncLimit {
		limit = MaxSyncLimit
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SyncPage{}, fmt.Errorf("store: sync: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var page SyncPage
	var head int64
	if err := tx.QueryRow(ctx, `SELECT value FROM log_counter WHERE id = 1`).Scan(&head); err != nil {
		return SyncPage{}, fmt.Errorf("store: sync: read head: %w", err)
	}

	// limit+1 so the boundary is observed rather than guessed: the extra row is
	// the difference between "the page is full" and "there is more behind it".
	rows, err := tx.Query(ctx, `
		SELECT m.id, m.conversation_id, m.author_id, m.seq, m.log_seq, m.at,
		       m.text, m.client_id, m.reply_to, m.edited_at, m.deleted
		  FROM messages m
		  JOIN conversation_members cm
		    ON cm.conversation_id = m.conversation_id AND cm.user_id = $1
		 WHERE m.log_seq > $2 AND m.log_seq <= $3
		 ORDER BY m.log_seq
		 LIMIT $4`, viewer, after, head, limit+1)
	if err != nil {
		return SyncPage{}, fmt.Errorf("store: sync: messages: %w", err)
	}
	msgs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (MessageRow, error) {
		var m MessageRow
		err := r.Scan(&m.ID, &m.ConversationID, &m.AuthorID, &m.Seq, &m.LogSeq, &m.At,
			&m.Text, &m.ClientID, &m.ReplyTo, &m.EditedAt, &m.Deleted)
		return m, err
	})
	if err != nil {
		return SyncPage{}, fmt.Errorf("store: sync: collect messages: %w", err)
	}

	page.HasMore = len(msgs) > limit
	if page.HasMore {
		msgs = msgs[:limit]
		page.HighWater = msgs[len(msgs)-1].LogSeq
	} else {
		page.HighWater = head
	}
	page.Messages = msgs

	if err := s.loadAttachments(ctx, tx, &page); err != nil {
		return SyncPage{}, err
	}
	if err := s.loadReplySources(ctx, tx, &page); err != nil {
		return SyncPage{}, err
	}
	if err := s.loadReadBy(ctx, tx, &page); err != nil {
		return SyncPage{}, err
	}
	if err := s.loadConversations(ctx, tx, viewer, after, &page); err != nil {
		return SyncPage{}, err
	}
	if err := s.loadUsers(ctx, tx, viewer, after, &page); err != nil {
		return SyncPage{}, err
	}
	return page, nil
}

func messageIDs(page *SyncPage) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(page.Messages))
	for _, m := range page.Messages {
		out = append(out, m.ID)
	}
	return out
}

func (s *Store) loadAttachments(ctx context.Context, tx pgx.Tx, page *SyncPage) error {
	page.Attachments = map[uuid.UUID][]AttachmentRow{}
	ids := messageIDs(page)
	if len(ids) == 0 {
		return nil
	}
	// ORDER BY position is here as well as in the mapper. Belt and braces on
	// purpose: the mapper sorts because it owns the wire's guarantee, and this
	// orders because a query that returns rows in an arbitrary order is one
	// somebody eventually reads without sorting.
	rows, err := tx.Query(ctx, `
		SELECT message_id, kind, position, storage_key, duration_ms, peaks,
		       transcript_state, transcript_json, filename, width, height, bytes, placeholder,
		       link_url, link_title, link_description, link_site_name, link_final_host
		  FROM attachments
		 WHERE message_id = ANY($1)
		 ORDER BY message_id, position`, ids)
	if err != nil {
		return fmt.Errorf("store: sync: attachments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mid uuid.UUID
		var a AttachmentRow
		// storage_key is NULL for a link card with no image (CANT-308). Scanning
		// NULL into a string fails the scan, which would take down the whole page
		// that holds one, so it goes through a pointer like the reply-source path
		// below.
		var storageKey *string
		if err := rows.Scan(&mid, &a.Kind, &a.Position, &storageKey, &a.DurationMs, &a.Peaks,
			&a.TranscriptState, &a.TranscriptJSON, &a.Filename, &a.Width, &a.Height,
			&a.Bytes, &a.Placeholder,
			&a.LinkURL, &a.LinkTitle, &a.LinkDescription, &a.LinkSiteName, &a.LinkFinalHost); err != nil {
			return fmt.Errorf("store: sync: scan attachment: %w", err)
		}
		a.StorageKey = derefStr(storageKey)
		page.Attachments[mid] = append(page.Attachments[mid], a)
	}
	return rows.Err()
}

// loadReplySources reads each referenced source AS IT IS NOW, which is what
// lets a reply to a voice note back-fill its preview when the transcript lands.
//
// THE CONVERSATION SCOPE IS A MEMBERSHIP GUARD, AND IT IS NOT THE SAME-THREAD
// CHECK. `src.id = ANY($1)` on its own reads ANY message by id, including one
// in a conversation this reader is not a member of — so a reply_to pointing
// there would serve its author and a 48-rune preview of its text to someone
// with no right to either. `AND src.conversation_id = ANY($2)` bounds the read
// to the conversations already on this page, every one of which the reader is
// a member of, because Sync selected them that way.
//
// It does NOT keep a ref inside its own thread: a reader in two conversations
// has both on the page, and a source in the other one passes this filter. That
// is wireview.sameConversation's job, and it is why ReplySource carries
// conversation_id rather than leaving the mapper to infer it.
//
// CANT-18's send path refuses to store a cross-conversation reply_to in the
// first place. Both of these are second lines: a row planted past it, or an
// edit, must not turn into a leak on the read side.
func (s *Store) loadReplySources(ctx context.Context, tx pgx.Tx, page *SyncPage) error {
	page.ReplySources = map[uuid.UUID]ReplySource{}
	var ids []uuid.UUID
	for _, m := range page.Messages {
		if m.ReplyTo != nil {
			ids = append(ids, *m.ReplyTo)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	seenConv := map[uuid.UUID]bool{}
	var convIDs []uuid.UUID
	for _, m := range page.Messages {
		if !seenConv[m.ConversationID] {
			seenConv[m.ConversationID] = true
			convIDs = append(convIDs, m.ConversationID)
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT src.id, src.conversation_id, src.author_id, src.text,
		       a.kind, a.storage_key, a.duration_ms, a.transcript_json
		  FROM messages src
		  LEFT JOIN LATERAL (
		       SELECT kind, storage_key, duration_ms, transcript_json
		         FROM attachments WHERE message_id = src.id
		        ORDER BY position LIMIT 1
		  ) a ON TRUE
		 WHERE src.id = ANY($1) AND src.conversation_id = ANY($2)`, ids, convIDs)
	if err != nil {
		return fmt.Errorf("store: sync: reply sources: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var src ReplySource
		var kind, storageKey *string
		var durationMs *int64
		var transcript []byte
		if err := rows.Scan(&src.MessageID, &src.ConversationID, &src.AuthorID, &src.Text,
			&kind, &storageKey, &durationMs, &transcript); err != nil {
			return fmt.Errorf("store: sync: scan reply source: %w", err)
		}
		if kind != nil {
			src.FirstAttachment = &AttachmentRow{
				Kind: *kind, StorageKey: derefStr(storageKey),
				DurationMs: durationMs, TranscriptJSON: transcript,
			}
		}
		page.ReplySources[src.MessageID] = src
	}
	return rows.Err()
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// loadConversations returns every conversation this page touches, PLUS any
// whose metadata changed above the caller's cursor — which is the whole of the
// wire's promise rather than the half of it this used to concede (CANT-89).
//
// TWO MARKERS, BECAUSE TWO KINDS OF CHANGE. `c.metadata_log_seq` moves when the
// SHARED metadata does — name, kind, membership, retention — and concerns every
// member. `cm.metadata_log_seq` moves when THIS viewer's own receipt advances,
// carrying first_unread_seq and muted to their other devices without waking
// anybody else's. The membership join scopes both, so a conversation the viewer
// is not in is unreachable through either.
//
// BOUNDED BY THE PAGE'S HIGH WATER, NOT BY head. The transaction is READ
// COMMITTED, so this statement takes a fresh snapshot after Sync read head and
// can see a marker that committed in between; and when the page truncates at
// `limit`, HighWater is the last message's log_seq rather than head — that is
// the cursor the client will send next, and a conversation above it has not
// been delivered to that cursor. The messages query is bounded for the same
// reason and by the same value.
//
// The bound applies ONLY to the marker sources. A conversation on the page
// because one of its messages is must always be served, whatever its marker
// says, or a client could receive a message for a conversation it has never
// heard of.
func (s *Store) loadConversations(ctx context.Context, tx pgx.Tx, viewer uuid.UUID, after int64, page *SyncPage) error {
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	for _, m := range page.Messages {
		if !seen[m.ConversationID] {
			seen[m.ConversationID] = true
			ids = append(ids, m.ConversationID)
		}
	}
	// NO EARLY RETURN ON AN EMPTY id LIST any more: a page with no messages
	// can still carry a conversation whose metadata moved, which is exactly the
	// case a rename with no new message produces.
	rows, err := tx.Query(ctx, `
		SELECT c.id, c.kind, c.name, c.last_seq, c.retention_days, cm.muted, cm.read_seq,
		       `+memberCountExpr+`,
		       `+firstUnreadSeqExpr+`,
		       om.other_member_id, om.other_member_name
		  FROM conversations c
		  JOIN conversation_members cm
		    ON cm.conversation_id = c.id AND cm.user_id = $2
		  `+otherMemberJoin+`
		 WHERE c.id = ANY($1)
		    OR (c.metadata_log_seq  > $3 AND c.metadata_log_seq  <= $4)
		    OR (cm.metadata_log_seq > $3 AND cm.metadata_log_seq <= $4)
		 ORDER BY c.id`, ids, viewer, after, page.HighWater)
	if err != nil {
		return fmt.Errorf("store: sync: conversations: %w", err)
	}
	page.Conversations, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ConversationRow, error) {
		var c ConversationRow
		err := r.Scan(&c.ID, &c.Kind, &c.Name, &c.LastSeq, &c.RetentionDays, &c.Muted, &c.ReadSeq,
			&c.MemberCount, &c.FirstUnreadSeq, &c.OtherMemberID, &c.OtherMemberName)
		return c, err
	})
	if err != nil {
		return fmt.Errorf("store: sync: collect conversations: %w", err)
	}
	return nil
}

// loadUsers returns every user this page references — a message author, a
// reply's author, or a member of a returned conversation — PLUS any whose name
// changed above the caller's cursor (CANT-89).
//
// The second half is what makes "a rename lands everywhere at once" true.
// Messages carry ids rather than embedded authors precisely so a rename is not
// frozen into every message ever sent; without a path for the changed record,
// it landed nowhere at once instead.
//
// REACHABILITY IS KEPT ON THE MARKER CLAUSE TOO — ruling 3. A bare
// `metadata_log_seq > $after` would serve every renamed account to every
// viewer, including people they share no room with, and would say when each was
// renamed. That is a widening of what /sync reveals, and deciding it in a query
// clause is how it would have happened. The EXISTS below is the same
// reachability loadUsers already has through the member path, applied to the
// new source: a rename reaches the people who can see the name.
//
// It also settles the corner cleanly. A user created and renamed before joining
// anything is served to nobody, and becomes visible the moment they join —
// because joining bumps the CONVERSATION, and the existing member path carries
// them.
func (s *Store) loadUsers(ctx context.Context, tx pgx.Tx, viewer uuid.UUID, after int64, page *SyncPage) error {
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	add := func(id uuid.UUID) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, m := range page.Messages {
		add(m.AuthorID)
	}
	for _, src := range page.ReplySources {
		add(src.AuthorID)
	}
	var convIDs []uuid.UUID
	for _, c := range page.Conversations {
		convIDs = append(convIDs, c.ID)
	}
	if len(convIDs) > 0 {
		rows, err := tx.Query(ctx,
			`SELECT DISTINCT user_id FROM conversation_members WHERE conversation_id = ANY($1)`, convIDs)
		if err != nil {
			return fmt.Errorf("store: sync: members: %w", err)
		}
		members, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return fmt.Errorf("store: sync: collect members: %w", err)
		}
		for _, id := range members {
			add(id)
		}
	}
	// No early return: a renamed user can be the only thing on the page.
	rows, err := tx.Query(ctx, `
		SELECT id, display_name, deactivated_at IS NOT NULL, kind = 'bot'
		  FROM users u
		 WHERE u.id = ANY($1)
		    OR (u.metadata_log_seq > $2 AND u.metadata_log_seq <= $3
		        AND EXISTS (
		            SELECT 1
		              FROM conversation_members mine
		              JOIN conversation_members theirs
		                ON theirs.conversation_id = mine.conversation_id
		             WHERE mine.user_id = $4 AND theirs.user_id = u.id))
		 ORDER BY id`, ids, after, page.HighWater, viewer)
	if err != nil {
		return fmt.Errorf("store: sync: users: %w", err)
	}
	page.Users, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserRow, error) {
		var u UserRow
		err := r.Scan(&u.ID, &u.DisplayName, &u.Deactivated, &u.Bot)
		return u, err
	})
	if err != nil {
		return fmt.Errorf("store: sync: collect users: %w", err)
	}
	return nil
}

// ServerTime is the timestamp a SyncResponse carries, read at serve time.
func ServerTime() time.Time { return time.Now().UTC() }

// conversationRowPerViewer is the per-viewer conversation row — the same shape
// loadConversations builds for a page, without that query's marker OR clause,
// because both callers below already know exactly which conversation they want
// and why.
//
// IT CORRELATES ON `cm` RATHER THAN ON A VIEWER BIND, and that is a correction
// rather than a tidy-up (CANT-114). Both per-reader parts of this row follow
// the MEMBERSHIP ROW, not a parameter: first_unread_seq already did, through
// firstUnreadSeqExpr, and the other-member name of a direct now does too. The
// `$2` that used to sit in the subquery and on the join was harmless while
// conversationRowOne was the only caller — CANT-75 asks for exactly one
// reader's row — and wrong the moment one statement had to answer for every
// member at once: a two-member direct would have been named for BOTH members
// from whichever side was bound, so each of them would have been introduced to
// a conversation named after themselves.
//
// cm.user_id LEADS THE SELECT LIST so the batched caller can key the rows it
// gets back by member. The single-viewer caller scans it and discards it, which
// is what it costs for the two statements to be one text rather than two that
// can drift.
const conversationRowPerViewer = `
	SELECT cm.user_id,
	       c.id, c.kind, c.name, c.last_seq, c.retention_days, cm.muted, cm.read_seq,
	       ` + memberCountExpr + `,
	       ` + firstUnreadSeqExpr + `,
	       om.other_member_id, om.other_member_name
	  FROM conversations c
	  JOIN conversation_members cm
	    ON cm.conversation_id = c.id
	  ` + otherMemberJoin

// otherMemberJoin resolves a direct conversation's other member for THIS row's
// own member (cm.user_id) — both the id (CANT-141) and the display name that
// was here first (CANT-20), from one evaluated LATERAL row rather than two
// queries that could disagree. Spliced into conversationRowPerViewer above and
// into loadConversations' own query, so there is exactly one text to keep
// right — CANT-114's own review caught these two queries drifting once
// already, which is why memberCountExpr and firstUnreadSeqExpr are consts and
// this is too (TestOtherMemberJoinIsSplicedExactlyTwice).
//
// THE kind = 'direct' GUARD LIVES INSIDE THIS SUBQUERY'S OWN WHERE, WITH ON
// TRUE ON THE JOIN ITSELF — NOT THE OTHER WAY AROUND
// (TestOtherMemberJoinGuardsInsideTheLateral pins the text shape). A LEFT
// JOIN's ON clause naming only the preserved (outer) side cannot be pushed
// down into a LATERAL subquery: Postgres evaluates the inner side for every
// outer row regardless of what the ON clause says, and applies it afterward as
// a plain join filter. Measured (EXPLAIN ANALYZE, a clean fixture of 40 groups
// and 10 directs, viewer a member of all 50): a guard on ON ran the inner join
// with loops=50 (every row); the same guard inside WHERE, with ON true, showed
// a One-Time Filter and ran it with loops=10 (only the directs) — a group
// conversation never evaluates this subquery at all with the guard in the
// right place.
const otherMemberJoin = `
	LEFT JOIN LATERAL (
		SELECT o.user_id AS other_member_id, u.display_name AS other_member_name
		  FROM conversation_members o
		  JOIN users u ON u.id = o.user_id
		 WHERE c.kind = 'direct' AND o.conversation_id = c.id AND o.user_id <> cm.user_id
		 ORDER BY u.display_name LIMIT 1
	) om ON true`

// scanConversationRow reads one row of conversationRowPerViewer: the member the
// row is for, and the conversation as that member sees it. One scan list for
// one select list, so a column added to the text above has exactly one place to
// be read.
func scanConversationRow(r interface{ Scan(...any) error }) (uuid.UUID, ConversationRow, error) {
	var viewer uuid.UUID
	var c ConversationRow
	err := r.Scan(&viewer, &c.ID, &c.Kind, &c.Name, &c.LastSeq, &c.RetentionDays, &c.Muted, &c.ReadSeq,
		&c.MemberCount, &c.FirstUnreadSeq, &c.OtherMemberID, &c.OtherMemberName)
	return viewer, c, err
}

// conversationRowsForMembers reads the conversation once FOR EVERY CURRENT
// MEMBER — conversationRowPerViewer with no viewer bind at all, so the one
// statement answers for each of them from their own side. CANT-114's
// introduction is the caller: the hub has to hand every attached member the
// record that member would have seen on /sync, and the alternative to this is a
// round trip per member inside a fan-out that runs on the goroutine serialising
// delivery for the whole instance.
//
// Runs on tx, so the rows come from the caller's own snapshot — for
// MessageForFanout that is the REPEATABLE READ snapshot the message and the
// member list were read in, which is what makes "the conversation as its
// members saw it at this message" a sentence that is true.
func (s *Store) conversationRowsForMembers(ctx context.Context, tx pgx.Tx, id uuid.UUID) (map[uuid.UUID]ConversationRow, error) {
	rows, err := tx.Query(ctx, conversationRowPerViewer+`
		 WHERE c.id = $1
		 ORDER BY cm.user_id`, id)
	if err != nil {
		return nil, fmt.Errorf("store: conversation rows: %w", err)
	}
	defer rows.Close()
	out := map[uuid.UUID]ConversationRow{}
	for rows.Next() {
		viewer, c, err := scanConversationRow(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan conversation row: %w", err)
		}
		out[viewer] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: conversation rows: %w", err)
	}
	return out, nil
}

// memberUsers reads every current member's user record, for the same
// introduction: a client being told about a conversation it has never held
// needs the names behind its member ids in the same breath, or it has an
// author_id it cannot render. Viewer-independent — a display name is the same
// for everyone — so this is one list rather than one per member.
//
// EVERY MEMBER, DEACTIVATED ONES INCLUDED, AND THAT IS NOT AN INCONSISTENCY
// WITH memberCountExpr (CANT-135). The count answers "how many people are in this
// room" and a deactivated person is not one of them; this answers "whose names
// does a client need in order to render what is on this page", and a deactivated
// person's old messages are still there with their author_id on them. A client
// that could not resolve that id would render a message from nobody. Their record
// now says `deactivated` so the client can render the difference.
//
// Ordered by id, like every other list this package returns, so a caller that
// does not sort is still deterministic.
func (s *Store) memberUsers(ctx context.Context, tx pgx.Tx, conv uuid.UUID) ([]UserRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT u.id, u.display_name, u.deactivated_at IS NOT NULL, u.kind = 'bot'
		  FROM users u
		  JOIN conversation_members cm ON cm.user_id = u.id
		 WHERE cm.conversation_id = $1
		 ORDER BY u.id`, conv)
	if err != nil {
		return nil, fmt.Errorf("store: member users: %w", err)
	}
	users, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserRow, error) {
		var u UserRow
		err := r.Scan(&u.ID, &u.DisplayName, &u.Deactivated, &u.Bot)
		return u, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: member users: collect: %w", err)
	}
	return users, nil
}

// conversationRowOne reads ONE conversation as viewer sees it — the
// SINGLE-VIEWER CASE of conversationRowPerViewer, narrowing the membership join
// to that one member and nothing else. CANT-75's find-or-create is its caller:
// having just created or found a direct conversation, it needs the identical
// row the client sees on /sync, and a second, looser query here is a second
// place the two could answer differently for the same conversation.
//
// Runs on tx so a caller that just wrote inside one transaction reads its own
// write rather than waiting for it to commit.
func (s *Store) conversationRowOne(ctx context.Context, tx pgx.Tx, id, viewer uuid.UUID) (ConversationRow, error) {
	_, c, err := scanConversationRow(tx.QueryRow(ctx, conversationRowPerViewer+`
		 WHERE c.id = $1 AND cm.user_id = $2`, id, viewer))
	if errors.Is(err, pgx.ErrNoRows) {
		// Either id does not exist or viewer is not a member — not_a_member
		// leaks nothing more than conversation_not_found already does for a
		// non-member send. UNREACHABLE TODAY, on two different arguments for
		// findOrCreateDirect's two paths, and worth stating separately rather
		// than as one blanket guarantee (CANT-75's review caught the
		// blanket version overclaiming). On the CREATED path, the row this
		// reads is the one this same transaction just inserted seconds
		// earlier — self-evidently present under its own snapshot. On the
		// FOUND path, nothing here is locked at all; what makes it safe is
		// that no production path removes a row from conversation_members —
		// a member never leaves a direct conversation. A caller that adds one
		// (departure, an admin removal) has to re-examine this comment rather
		// than trust it.
		return ConversationRow{}, fmt.Errorf("store: conversation %s: %w", id, ErrNotAMember)
	}
	if err != nil {
		return ConversationRow{}, fmt.Errorf("store: read conversation: %w", err)
	}
	return c, nil
}
