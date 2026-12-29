package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ---------------------------------------------------------------------------
// fixtures

// ptr is for NewMessage's one optional field, Text: a message may carry only
// attachments, which is what the column's nullability is for. ClientID is NOT
// optional — CANT-14 requires it and refuses the zero value, because a
// forgotten key would opt that send out of deduplication silently.
func ptr[T any](v T) *T { return &v }

// mustScan reads a one-row query and fails the test if it errors.
//
// CANT-79: the unchecked `pool.QueryRow(...).Scan(&x)` this replaces leaves x
// at its zero value when the query fails, so an assertion cannot tell "the
// property holds" from "the query never ran". That is harmless where the
// expected value is non-zero and fatal where it is not, and the difference is
// invisible at the call site — so no call site gets to make the choice.
func mustScan(t *testing.T, row pgx.Row, dest ...any) {
	t.Helper()
	if err := row.Scan(dest...); err != nil {
		t.Fatalf("scan: %v", err)
	}
}

// discardLogger is what a test passes when it is not asserting on refusal logs.
// Deliberately explicit rather than a nil-means-discard default in New: a store
// whose refusals vanish is a store whose refusals are invisible in production,
// so dropping them is a thing a caller says out loud.
func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// captureLogger returns a logger and the buffer it writes to, for the tests
// that assert on what a refusal recorded. JSON so the assertions can be about
// FIELDS rather than about a rendered line — the shape is what Dozzle and
// Datadog read, and asserting on prose would pass while the shape drifted.
func captureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

// logLines decodes the captured buffer, one map per record.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func mkUser(ctx context.Context, t *testing.T, pool *pgxpool.Pool, handle string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, handle, display_name) VALUES ($1, $2, $2)`, id, handle); err != nil {
		t.Fatalf("mkUser(%s): %v", handle, err)
	}
	return id
}

func mkDevice(ctx context.Context, t *testing.T, pool *pgxpool.Pool, user uuid.UUID, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO devices (id, user_id, name) VALUES ($1, $2, $3)`, id, user, name); err != nil {
		t.Fatalf("mkDevice: %v", err)
	}
	return id
}

// mkGroup creates a conversation and, since CANT-83, JOINS the given users to
// it. The members are variadic rather than required so the handful of tests
// that assert on an empty conversation still read as asking for one.
//
// Every send-test grew a member argument at once when the membership check
// landed: thirteen tests had been sending into conversations their author was
// not in, which the store now refuses with not_a_member. That is the criterion
// biting rather than churn — the seeds were describing a state the send path
// had no opinion about, and now it does.
func mkGroup(ctx context.Context, t *testing.T, pool *pgxpool.Pool, name string, members ...uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, name) VALUES ($1, 'group', $2)`, id, name); err != nil {
		t.Fatalf("mkGroup: %v", err)
	}
	for _, u := range members {
		mkMember(ctx, t, pool, id, u)
	}
	return id
}

// mkMember joins one user to one conversation. Separate from mkGroup because
// CANT-83's tests add and remove membership after the fact.
func mkMember(ctx context.Context, t *testing.T, pool *pgxpool.Pool, conv, user uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversation_members (conversation_id, user_id) VALUES ($1, $2)`,
		conv, user); err != nil {
		t.Fatalf("mkMember: %v", err)
	}
}

func seqs(ctx context.Context, t *testing.T, pool *pgxpool.Pool, conv uuid.UUID) []int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT seq FROM messages WHERE conversation_id = $1 ORDER BY seq`, conv)
	if err != nil {
		t.Fatalf("seqs: %v", err)
	}
	// CANT-79: pgx.CollectRows checks rows.Err() and closes, so a truncated
	// iteration is an ERROR here rather than a short slice. Hand-rolling the
	// loop is what let that slip — rows.Next() returns false on failure as well
	// as on exhaustion, and any prefix of a dense sequence is dense, so
	// assertDense would have gone green on one. In the test whose own comment
	// says a bigserial would have left n-1 holes here.
	out, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("seqs: iteration ended early, so any assertion over it would be vacuous: %v", err)
	}
	return out
}

// assertDense is the property the wire promises every client: if you can see
// seq 4 and seq 6 you may assume seq 5 exists and you are missing it.
func assertDense(t *testing.T, got []int64) {
	t.Helper()
	for i, s := range got {
		if want := int64(i + 1); s != want {
			t.Fatalf("seq is not dense: got %v, first gap at position %d (have %d, want %d)", got, i, s, want)
		}
	}
}

// ---------------------------------------------------------------------------
// Criterion 0 — one counter for the whole deployment

func TestLogCounterIsOneRowDeploymentWide(t *testing.T) {
	ctx, pool := freshDB(t)

	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM log_counter`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("log_counter holds %d rows, want exactly 1 for the whole deployment", n)
	}

	// Enforced by a constraint rather than by convention. A second row is what
	// a per-account counter would look like on its first day, and a per-account
	// counter would be DENSE — which inverts the entire seq/log_seq division of
	// labour, silently, because a dense counter passes every test a sparse one
	// does.
	_, err := pool.Exec(ctx, `INSERT INTO log_counter (id, value) VALUES (2, 0)`)
	if err == nil {
		t.Fatal("a second log_counter row was accepted; CHECK (id = 1) is not doing its job")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Errorf("second row rejected by %v, want a check-constraint violation", err)
	}
}

// ---------------------------------------------------------------------------
// Criteria 1-3 — idempotency

// Criterion 1. The wire is normative: "The server deduplicates on
// (account, client_id)". Rev 2 of the plan said (sender_device_id, client_id),
// and sender_device_id is nullable for bots — Postgres treats NULLs as
// distinct in a unique constraint, so that scope would have given every
// device-less sender NO deduplication at all while the schema promised the
// opposite. A retried bot post after an ambiguous failure would be a double
// post, which is exactly what client_id exists to prevent.
func TestDedupScopeIsAuthorNotDevice(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	bot := mkUser(ctx, t, pool, "bot")
	conv := mkGroup(ctx, t, pool, "room", bot)
	key := uuid.New()

	first, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: bot, ClientID: key, Text: ptr("hello")})
	if err != nil {
		t.Fatalf("first send from a device-less sender: %v", err)
	}
	if first.Duplicate {
		t.Fatal("the first send reported itself a duplicate")
	}

	again, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: bot, ClientID: key, Text: ptr("hello")})
	if err != nil {
		t.Fatalf("replay from a device-less sender: %v", err)
	}
	if !again.Duplicate || again.ID != first.ID {
		t.Fatalf("a bot replay created a second message: %v then %v", first, again)
	}

	// And the same key from two devices of one account is ONE message, which
	// is the other half of what (author_id, client_id) means.
	human := mkUser(ctx, t, pool, "human")
	mkMember(ctx, t, pool, conv, human)
	phone := mkDevice(ctx, t, pool, human, "phone")
	laptop := mkDevice(ctx, t, pool, human, "laptop")
	shared := uuid.New()

	a, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: human, SenderDeviceID: &phone, ClientID: shared, Text: ptr("hi")})
	if err != nil {
		t.Fatalf("send from phone: %v", err)
	}
	b, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: human, SenderDeviceID: &laptop, ClientID: shared, Text: ptr("hi")})
	if err != nil {
		t.Fatalf("send from laptop: %v", err)
	}
	if b.ID != a.ID {
		t.Errorf("one key from two devices of one account made two messages: %v, %v", a, b)
	}
}

// Criterion 2. The whole reason the ordering is a ruling: ON CONFLICT commits
// either way, so a replay under the tempting idiom draws both ordinals, inserts
// nothing, and burns a seq — a permanent hole the client reads as a lost
// message, and one no single-threaded test notices.
func TestReplayDrawsNoOrdinalsAndLeavesSeqDense(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)

	keys := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	for i, k := range keys {
		if _, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: k, Text: ptr(fmt.Sprintf("m%d", i))}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}

	var lastSeq, counter int64
	mustScan(t, pool.QueryRow(ctx, `SELECT last_seq FROM conversations WHERE id = $1`, conv), &lastSeq)
	mustScan(t, pool.QueryRow(ctx, `SELECT value FROM log_counter WHERE id = 1`), &counter)

	// Replay every key, twice over.
	for range 2 {
		for i, k := range keys {
			got, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: k, Text: ptr(fmt.Sprintf("m%d", i))})
			if err != nil {
				t.Fatalf("replay %d: %v", i, err)
			}
			if !got.Duplicate {
				t.Errorf("replay of key %d was not reported as a duplicate", i)
			}
		}
	}

	var lastSeqAfter, counterAfter int64
	mustScan(t, pool.QueryRow(ctx, `SELECT last_seq FROM conversations WHERE id = $1`, conv), &lastSeqAfter)
	mustScan(t, pool.QueryRow(ctx, `SELECT value FROM log_counter WHERE id = 1`), &counterAfter)

	if lastSeqAfter != lastSeq {
		t.Errorf("a replay burned a seq: last_seq %d -> %d", lastSeq, lastSeqAfter)
	}
	if counterAfter != counter {
		t.Errorf("a replay burned a log_seq: log_counter %d -> %d", counter, counterAfter)
	}
	assertDense(t, seqs(ctx, t, pool, conv))
}

// Criterion 3. N concurrent sends under one key produce one message and NO
// error: the unique violation is caught, rolled back and re-read, never
// surfaced. CANT-18's Done-when requires exactly this.
func TestConcurrentSendsUnderOneKey(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)
	key := uuid.New()

	const n = 12
	var wg sync.WaitGroup
	results := make([]Sent, n)
	errs := make([]error, n)
	start := make(chan struct{})

	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: key, Text: ptr("once")})
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("send %d returned an error: %v", i, err)
		}
	}
	for i, r := range results {
		if r.ID != results[0].ID {
			t.Errorf("send %d got a different message id: %v vs %v", i, r.ID, results[0].ID)
		}
	}

	var count int64
	mustScan(t, pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE author_id = $1 AND client_id = $2`, u, key), &count)
	if count != 1 {
		t.Errorf("%d concurrent sends under one key produced %d messages, want 1", n, count)
	}

	// The losers' rollbacks un-drew their ordinals, because both counters are
	// rows. A bigserial would have left n-1 holes here.
	assertDense(t, seqs(ctx, t, pool, conv))

	var counter int64
	mustScan(t, pool.QueryRow(ctx, `SELECT value FROM log_counter WHERE id = 1`), &counter)
	if counter != 1 {
		t.Errorf("log_counter = %d after %d racing sends of one message, want 1", counter, n)
	}
}

// Within one conversation, ascending log_seq implies ascending seq, under real
// contention and with every send landing.
//
// This is the WEAKER half of Invariant 1. The strong claim — ascending log_seq
// implies ascending COMMIT order, deployment-wide — is what a bigserial
// violates, and it is not falsifiable from inside a single conversation whose
// row lock already orders both draws. CANT-19 owns that property test and is
// written so it fails against a bigserial; this one guards the ordering a
// client actually applies, which is per conversation.
func TestConcurrentDistinctSendsStayDenseAndOrdered(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)

	const n = 25
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr(fmt.Sprintf("m%d", i))})
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	assertDense(t, seqs(ctx, t, pool, conv))

	// Within one conversation, log_seq order and seq order agree. A client
	// discovers by log_seq and orders by seq; if the two disagree it applies a
	// conversation out of order.
	rows, err := pool.Query(ctx,
		`SELECT seq, log_seq FROM messages WHERE conversation_id = $1 ORDER BY log_seq`, conv)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	// ForEachRow returns rows.Err(), so a truncated read cannot pass as a short
	// agreement: "ascending log_seq implies ascending seq" over a prefix is
	// vacuously true after one row.
	var seq, logSeq, prev int64
	if _, err := pgx.ForEachRow(rows, []any{&seq, &logSeq}, func() error {
		if seq <= prev {
			return fmt.Errorf("ascending log_seq did not imply ascending seq: saw seq %d after %d", seq, prev)
		}
		prev = seq
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------------------
// Criterion 4 — head_seq is served, not stored

func TestHeadSeqIsNotAColumn(t *testing.T) {
	ctx, pool := freshDB(t)
	for _, table := range []string{"conversations", "messages"} {
		var exists bool
		err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = 'public' AND table_name = $1 AND column_name = 'head_seq')`,
			table).Scan(&exists)
		if err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Errorf("%s.head_seq exists; head_seq and last_seq are one number stored twice", table)
		}
	}
}

// ---------------------------------------------------------------------------
// Criterion 7 — the retention sweep can actually run

// CANT-67 deletes messages on a timer and is Mode C for that reason. Proving
// the FKs let it run belongs HERE, before that ticket is written: RESTRICT on
// reply_to would make the sweep fail every time it reached a source with a
// reply, which is always, because a reply is newer than its source by
// definition.
func TestSweepCanDeleteAMessageWithRepliesAndAttachments(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)

	source, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr("the original")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO attachments (id, message_id, kind, storage_key, position, duration_ms, peaks, transcript_state)
		VALUES ($1, $2, 'voice', 'k/1', 0, 1200, ARRAY[0,50,100]::smallint[], 'ready')`,
		uuid.New(), source.ID); err != nil {
		t.Fatalf("attach: %v", err)
	}

	// reply_to is part of the send now rather than a follow-up UPDATE, so the
	// column this test is about is written by the path under test.
	reply, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr("the reply"), ReplyTo: &source.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM messages WHERE id = $1`, source.ID); err != nil {
		t.Fatalf("the retention sweep cannot delete a message with a reply and an attachment: %v", err)
	}

	// The reply survives with a null ref — the wire builds ReplyRef live and
	// Message.reply_to is optional, so a swept source is already "no ref".
	var replyTo *uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT reply_to FROM messages WHERE id = $1`, reply.ID).Scan(&replyTo); err != nil {
		t.Fatalf("reply vanished with its source: %v", err)
	}
	if replyTo != nil {
		t.Errorf("reply_to = %v after the source was swept, want NULL", replyTo)
	}

	// The attachment row went with the message. The BYTES are CANT-47's and
	// CANT-67's problem and are not claimed here.
	var attachments int
	mustScan(t, pool.QueryRow(ctx, `SELECT count(*) FROM attachments WHERE message_id = $1`, source.ID), &attachments)
	if attachments != 0 {
		t.Errorf("%d attachment rows outlived their message; message_id is not CASCADE", attachments)
	}
}

// The other half of Ruling 4: an author who has written anything cannot be
// deleted. That is the single fact that keeps CANT-33 off the Mode C list —
// a Purser offboard deactivates, and cannot destroy authored messages.
// (Its store and door sub-tasks — CANT-130, CANT-134, CANT-131 — are on that
// list since ruling 8, for the generating rule's OTHER half: they decide who
// can be enrolled as whom. This test is about the first half, and CANT-134's
// own tests assert that an offboard writes nothing to messages at all.)
func TestAnAuthorWithMessagesCannotBeDeleted(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)
	if _, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr("hello")}); err != nil {
		t.Fatal(err)
	}

	// The membership row goes FIRST, so only one FK is left to refuse the
	// delete. Without this the conversation_members.user_id FK — also ON
	// DELETE RESTRICT — answers first, and this test passes without ever
	// touching messages.author_id, which is the column CANT-33's exemption
	// actually rests on. Confirmed the hard way: asserting the constraint name
	// before removing this row reported conversation_members_user_id_fkey.
	if _, err := pool.Exec(ctx, `DELETE FROM conversation_members WHERE user_id = $1`, u); err != nil {
		t.Fatalf("could not clear membership before the delete: %v", err)
	}

	_, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, u)
	if err == nil {
		t.Fatal("an author with messages was deleted; CANT-33's Mode A exemption rests on this being impossible")
	}
	// The CONSTRAINT NAME, not just the SQLSTATE. mkGroup now inserts a
	// conversation_members row whose user_id is also ON DELETE RESTRICT, so
	// either FK produces 23503 and a code-only assertion cannot tell them
	// apart — this test would stay green with messages.author_id changed to
	// CASCADE, while CLAUDE.md rests CANT-33's Mode A exemption on exactly
	// that column being RESTRICT. Same failure shape as CANT-79.
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("delete refused by %v, want a foreign-key violation", err)
	}
	if pgErr.ConstraintName != "messages_author_id_fkey" {
		t.Errorf("delete refused by %q, want messages_author_id_fkey — the membership FK also "+
			"RESTRICTs, so this test only proves what CANT-33 needs if it names the constraint",
			pgErr.ConstraintName)
	}

	// The offboard path that does work.
	if _, err := pool.Exec(ctx, `UPDATE users SET deactivated_at = now() WHERE id = $1`, u); err != nil {
		t.Errorf("deactivation, the path Purser is supposed to use, failed: %v", err)
	}
}

// A revoked device is still referenced by everything it ever sent.
func TestADeviceWithMessagesCannotBeDeleted(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	d := mkDevice(ctx, t, pool, u, "phone")
	conv := mkGroup(ctx, t, pool, "room", u)
	if _, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, SenderDeviceID: &d, ClientID: uuid.New(), Text: ptr("hello")}); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `DELETE FROM devices WHERE id = $1`, d); err == nil {
		t.Fatal("a device with messages was deleted; CANT-30 revocation must be a column, not a delete")
	}
	if _, err := pool.Exec(ctx, `UPDATE devices SET revoked_at = now() WHERE id = $1`, d); err != nil {
		t.Errorf("revocation failed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Criterion 11 — a direct conversation is unique per pair

func TestConcurrentFindOrCreateDirectMakesOneConversation(t *testing.T) {
	ctx, pool := freshDB(t)
	a := mkUser(ctx, t, pool, "alice")
	b := mkUser(ctx, t, pool, "bob")

	// The two ids sorted and joined — the same key from either side.
	key := directKey(a, b)
	if key != directKey(b, a) {
		t.Fatal("direct_key is not order-independent")
	}

	const n = 10
	var wg sync.WaitGroup
	created := make([]int, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tag, err := pool.Exec(ctx, `
				INSERT INTO conversations (id, kind, direct_key) VALUES ($1, 'direct', $2)
				ON CONFLICT DO NOTHING`, uuid.New(), key)
			if err == nil {
				created[i] = int(tag.RowsAffected())
			}
		}()
	}
	close(start)
	wg.Wait()

	var count int
	mustScan(t, pool.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE direct_key = $1`, key), &count)
	if count != 1 {
		t.Errorf("%d concurrent find-or-create calls made %d direct conversations for one pair, want 1", n, count)
	}
	// The other half of the property, which was being collected and dropped:
	// exactly one caller should report having inserted. If ON CONFLICT silently
	// matched nothing, count would still be 1 and this would be 0.
	inserted := 0
	for _, c := range created {
		inserted += c
	}
	if inserted != 1 {
		t.Errorf("%d of %d callers reported an insert, want exactly 1", inserted, n)
	}

	// Promotion to a group nulls direct_key and supplies a name, which frees
	// the pair to have a direct again.
	if _, err := pool.Exec(ctx, `
		UPDATE conversations SET kind = 'group', name = 'the three of us', direct_key = NULL
		WHERE direct_key = $1`, key); err != nil {
		t.Fatalf("promotion to group: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, direct_key) VALUES ($1, 'direct', $2)`, uuid.New(), key); err != nil {
		t.Errorf("after promotion the pair could not start a new direct: %v", err)
	}
}

// directKey is metadata.go's own — production code now computes it, so the
// test calls that rather than keeping a second copy that could drift from it.

// A group with no name, and a direct with one, are both refused.
func TestConversationNameRules(t *testing.T) {
	ctx, pool := freshDB(t)

	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind) VALUES ($1, 'group')`, uuid.New()); err == nil {
		t.Error("a group with no name was accepted")
	}
	// A DM has no name: the rail shows the OTHER member, which is per reader.
	a, b := mkUser(ctx, t, pool, "a"), mkUser(ctx, t, pool, "b")
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, direct_key) VALUES ($1, 'direct', $2)`,
		uuid.New(), directKey(a, b)); err != nil {
		t.Errorf("a direct with no name was refused: %v", err)
	}
}

// A direct with no direct_key would defeat the partial unique index, because a
// unique index does not constrain NULLs — two of them would both be accepted
// and the pair would have two threads, each with its own dense seq. Same
// NULL-distinctness hole Ruling 2 rejected for (sender_device_id, client_id).
func TestDirectMustCarryItsKey(t *testing.T) {
	ctx, pool := freshDB(t)

	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind) VALUES ($1, 'direct')`, uuid.New()); err == nil {
		t.Error("a direct with no direct_key was accepted; the partial unique index cannot see it")
	}
	// A group has no pair, so it must still be allowed to have none.
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, name) VALUES ($1, 'group', 'g')`, uuid.New()); err != nil {
		t.Errorf("a group with no direct_key was refused: %v", err)
	}
	// And promotion still works: kind and direct_key change in one statement.
	x, y := mkUser(ctx, t, pool, "x"), mkUser(ctx, t, pool, "y")
	id := uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, direct_key) VALUES ($1, 'direct', $2)`, id, directKey(x, y)); err != nil {
		t.Fatalf("direct with a key: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE conversations SET kind = 'group', name = 'the three of us', direct_key = NULL WHERE id = $1`,
		id); err != nil {
		t.Errorf("promotion to group was refused by the direct_key check: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Criteria 8-10 — the small ones with sharp edges

// Ruling 5. CANT-67 is Mode C precisely because reading this column wrongly
// deletes everything: NULL means inherit the global infinite default, not
// "zero days".
func TestRetentionDaysNullMeansInheritInfinite(t *testing.T) {
	ctx, pool := freshDB(t)

	// Zero is not expressible, here or on the wire (minimum: 1).
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, name, retention_days) VALUES ($1, 'group', 'g', 0)`,
		uuid.New()); err == nil {
		t.Error("retention_days = 0 was accepted; the wire says minimum 1 and the sweep would read it as delete-everything")
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, kind, name, retention_days) VALUES ($1, 'group', 'g1', NULL)`,
		uuid.New()); err != nil {
		t.Errorf("retention_days = NULL was refused: %v", err)
	}

	// The meaning travels with the column, so CANT-67's test can be written
	// against something other than this conversation.
	var comment string
	err := pool.QueryRow(ctx, `
		SELECT col_description('conversations'::regclass, ordinal_position)
		FROM information_schema.columns
		WHERE table_name = 'conversations' AND column_name = 'retention_days'`).Scan(&comment)
	if err != nil {
		t.Fatalf("read column comment: %v", err)
	}
	for _, want := range []string{"NULL", "infinite"} {
		if !strings.Contains(comment, want) {
			t.Errorf("conversations.retention_days comment does not say what NULL means (missing %q): %q", want, comment)
		}
	}
}

// Criterion 9 — the wire bounds peaks' ELEMENTS as well as its length.
func TestPeaksBoundsElementsAndLength(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)
	m, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr("voice")})
	if err != nil {
		t.Fatal(err)
	}

	insert := func(peaks string) error {
		_, err := pool.Exec(ctx, fmt.Sprintf(`
			INSERT INTO attachments (id, message_id, kind, storage_key, position, duration_ms, peaks, transcript_state)
			VALUES ($1, $2, 'voice', 'k', $3, 100, %s, 'pending')`, peaks),
			uuid.New(), m.ID, nextPos())
		return err
	}

	if err := insert(`ARRAY[0,50,100]::smallint[]`); err != nil {
		t.Errorf("a valid peaks array was refused: %v", err)
	}
	if err := insert(`ARRAY[0,50,101]::smallint[]`); err == nil {
		t.Error("peaks element 101 was accepted; the wire's maximum is 100")
	}
	if err := insert(`ARRAY[-1]::smallint[]`); err == nil {
		t.Error("peaks element -1 was accepted; the wire's minimum is 0")
	}
	if err := insert(`(SELECT array_agg(50)::smallint[] FROM generate_series(1,513))`); err == nil {
		t.Error("513 peaks were accepted; the wire's maxItems is 512")
	}
	if err := insert(`(SELECT array_agg(50)::smallint[] FROM generate_series(1,512))`); err != nil {
		t.Errorf("512 peaks were refused: %v", err)
	}
}

var posCounter int

func nextPos() int { posCounter++; return posCounter }

// Ruling 6 — a voice note without a transcript state cannot be stored, because
// Transcript is a REQUIRED field of VoiceAttachment: without it the server
// cannot serve a voice note at all, not even a pending one.
func TestPerKindRequiredFields(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)
	m, err := st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr("attachments")})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		cols    string
		vals    string
		wantErr bool
	}{
		{"voice with everything", "duration_ms, peaks, transcript_state", "100, ARRAY[1]::smallint[], 'pending'", false},
		{"voice with no transcript_state", "duration_ms, peaks", "100, ARRAY[1]::smallint[]", true},
		{"voice with no peaks", "duration_ms, transcript_state", "100, 'pending'", true},
		{"voice with no duration", "peaks, transcript_state", "ARRAY[1]::smallint[], 'pending'", true},
		{"unknown transcript state", "duration_ms, peaks, transcript_state", "100, ARRAY[1]::smallint[], 'queued'", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, fmt.Sprintf(`
				INSERT INTO attachments (id, message_id, kind, storage_key, position, %s)
				VALUES ($1, $2, 'voice', 'k', $3, %s)`, tc.cols, tc.vals),
				uuid.New(), m.ID, nextPos())
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}

	imageCases := []struct {
		name    string
		cols    string
		vals    string
		wantErr bool
	}{
		{"image with everything", "filename, width, height, bytes", "'a.png', 10, 10, 900", false},
		{"image with no dimensions", "filename, bytes", "'a.png', 900", true},
		{"image with no filename", "width, height, bytes", "10, 10, 900", true},
		{"zero width", "filename, width, height, bytes", "'a.png', 0, 10, 900", true},
	}
	for _, tc := range imageCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(ctx, fmt.Sprintf(`
				INSERT INTO attachments (id, message_id, kind, storage_key, position, %s)
				VALUES ($1, $2, 'image', 'k', $3, %s)`, tc.cols, tc.vals),
				uuid.New(), m.ID, nextPos())
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

// Criterion 10 — messages.at is server-assigned. Client clocks would put `at`
// order in disagreement with seq order, and the wire promises timestamps sort
// chronologically as strings.
func TestMessageAtIsServerAssigned(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())

	var def *string
	err := pool.QueryRow(ctx, `
		SELECT column_default FROM information_schema.columns
		WHERE table_name = 'messages' AND column_name = 'at'`).Scan(&def)
	if err != nil {
		t.Fatal(err)
	}
	if def == nil || !strings.Contains(*def, "clock_timestamp") {
		t.Fatalf("messages.at default = %v, want clock_timestamp() — now() is the transaction's start time and can order two concurrent inserts opposite to the row lock that ordered their seqs", def)
	}

	// And `at` order agrees with seq order for sends that actually raced.
	u := mkUser(ctx, t, pool, "u")
	conv := mkGroup(ctx, t, pool, "room", u)
	const n = 15
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			st.SendMessage(ctx, NewMessage{ConversationID: conv, AuthorID: u, ClientID: uuid.New(), Text: ptr("m")})
		}()
	}
	close(start)
	wg.Wait()

	var disagreements int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT seq,
			       lag(at) OVER (ORDER BY seq) AS prev_at,
			       at
			FROM messages WHERE conversation_id = $1
		) t WHERE prev_at IS NOT NULL AND at < prev_at`, conv).Scan(&disagreements); err != nil {
		t.Fatal(err)
	}
	if disagreements != 0 {
		t.Errorf("%d messages have an `at` earlier than the message before them by seq", disagreements)
	}
}

// ---------------------------------------------------------------------------
// Criterion 5 — the shape matches the plan, column for column
//
// The plan is the decision of record and its tables are the acceptance
// contract. This is the test that makes them one thing rather than two: a
// column that drifts from the approved shape fails here, named.

type col struct {
	name     string
	dataType string
	nullable bool
}

// plannedTableCount is how many tables the plan has, in ONE place.
//
// Three tests assert on it — the column-for-column plan below, the up-down-up
// round trip, and the concurrent migrator — and before CANT-28 each carried
// its own literal. A migration that adds a table then reads as three unrelated
// failures, one of which (the concurrency one) looks like a regression in
// something it has nothing to do with.
const plannedTableCount = 12

func TestSchemaMatchesThePlanColumnForColumn(t *testing.T) {
	ctx, pool := freshDB(t)

	want := map[string][]col{
		"users": {
			{"id", "uuid", false},
			{"handle", "text", false},
			{"display_name", "text", false},
			{"created_at", "timestamp with time zone", false},
			{"metadata_log_seq", "bigint", false},
			{"deactivated_at", "timestamp with time zone", true},
			{"kind", "text", false},
			// CANT-130. NULL for every person soakrig provisioned and for
			// every bot (users_bot_has_no_email); EnsurePerson is what
			// starts requiring one, and only for a person it creates itself.
			{"email", "text", true},
		},
		"devices": {
			{"id", "uuid", false},
			{"user_id", "uuid", false},
			{"name", "text", false},
			{"created_at", "timestamp with time zone", false},
			{"last_seen_at", "timestamp with time zone", true},
			{"revoked_at", "timestamp with time zone", true},
			{"kind", "text", true},
			{"client", "text", true},
		},
		"conversations": {
			{"id", "uuid", false},
			{"kind", "text", false},
			{"name", "text", true},
			{"direct_key", "text", true},
			{"last_seq", "bigint", false},
			{"retention_days", "integer", true},
			{"created_at", "timestamp with time zone", false},
			{"metadata_log_seq", "bigint", false},
			{"create_key", "text", true}, // 0011, CANT-266
		},
		"conversation_members": {
			{"conversation_id", "uuid", false},
			{"user_id", "uuid", false},
			{"joined_at", "timestamp with time zone", false},
			{"read_seq", "bigint", false},
			{"muted", "boolean", false},
			{"metadata_log_seq", "bigint", false},
		},
		"messages": {
			{"id", "uuid", false},
			{"conversation_id", "uuid", false},
			{"author_id", "uuid", false},
			{"seq", "bigint", false},
			{"log_seq", "bigint", false},
			{"updated_log_seq", "bigint", false},
			{"at", "timestamp with time zone", false},
			{"text", "text", true},
			{"reply_to", "uuid", true},
			{"client_id", "uuid", true},
			{"sender_device_id", "uuid", true},
			{"edited_at", "timestamp with time zone", true},
			{"deleted", "boolean", false},
			{"transcript_text", "text", true},
		},
		"attachments": {
			{"id", "uuid", false},
			{"message_id", "uuid", false},
			{"kind", "text", false},
			// NULLABLE, FOR kind = link ONLY (0014, CANT-321): a card with no image
			// has no blob. attachments_storage_key_present refuses a NULL on any
			// other kind.
			{"storage_key", "text", true},
			{"position", "integer", false},
			{"duration_ms", "integer", true},
			{"peaks", "ARRAY", true},
			{"transcript_state", "text", true},
			{"transcript_json", "jsonb", true},
			{"filename", "text", true},
			{"width", "integer", true},
			{"height", "integer", true},
			{"bytes", "bigint", true},
			{"placeholder", "text", true},
			// kind = link only (0014, CANT-321).
			{"link_url", "text", true},
			{"link_title", "text", true},
			{"link_description", "text", true},
			{"link_site_name", "text", true},
			{"link_final_host", "text", true},
		},
		// CANT-309's. The columns 0013 gives a pending upload; the sketch in
		// docs/decisions/cant-47-media-storage.md plus duration_ms and peaks,
		// which CANT-56 fills for voice.
		"uploads": {
			{"id", "uuid", false},
			{"uploader", "uuid", false},
			{"kind", "text", false},
			{"storage_key", "text", true}, // NULL for a link with no image (0014)
			{"thumb_key", "text", true},
			{"bytes", "bigint", false},
			{"width", "integer", true},
			{"height", "integer", true},
			{"placeholder", "text", true},
			{"filename", "text", true},
			{"duration_ms", "integer", true},
			{"peaks", "ARRAY", true},
			{"created_at", "timestamp with time zone", false},
			{"consumed_at", "timestamp with time zone", true},
			{"link_url", "text", true},
			{"link_title", "text", true},
			{"link_description", "text", true},
			{"link_site_name", "text", true},
			{"link_final_host", "text", true},
		},
		// 0017, CANT-51.
		"push_tokens": {
			{"device_id", "uuid", false},
			{"token", "text", false},
			{"updated_at", "timestamp with time zone", false},
		},
		"log_counter": {
			{"id", "integer", false},
			{"value", "bigint", false},
		},
		"enrollment_tokens": {
			{"id", "uuid", false},
			{"user_id", "uuid", false},
			{"token_hash", "bytea", false},
			{"issued_at", "timestamp with time zone", false},
			{"expires_at", "timestamp with time zone", false},
			{"redeemed_at", "timestamp with time zone", true},
			{"redeemed_by_device", "uuid", true},
			{"superseded_at", "timestamp with time zone", true},
			// 0018, CANT-427.
			{"minted_by_device", "uuid", true},
		},
		"refresh_tokens": {
			{"id", "uuid", false},
			{"device_id", "uuid", false},
			{"token_hash", "bytea", false},
			{"family_id", "uuid", false},
			{"replaced_by", "uuid", true},
			{"issued_at", "timestamp with time zone", false},
			{"expires_at", "timestamp with time zone", false},
			{"revoked_at", "timestamp with time zone", true},
		},
		"access_tokens": {
			{"id", "uuid", false},
			{"token_hash", "bytea", false},
			{"user_id", "uuid", false},
			{"device_id", "uuid", true},
			{"issued_at", "timestamp with time zone", false},
			// NULLABLE, AND ONLY FOR A BOT. 0007's CHECK ties it to device_id:
			// no device, no expiry. A person's access token can never acquire a
			// NULL here, which is what keeps "15 minutes" from being one bad
			// INSERT away from "forever".
			{"expires_at", "timestamp with time zone", true},
			{"revoked_at", "timestamp with time zone", true},
		},
	}

	// The constant and the plan cannot drift: everything else counts tables,
	// and this is the map that says what they are.
	if len(want) != plannedTableCount {
		t.Fatalf("the plan has %d tables and plannedTableCount says %d", len(want), plannedTableCount)
	}

	for table, cols := range want {
		got := describeTable(ctx, t, pool, table)
		byName := map[string]col{}
		for _, c := range got {
			byName[c.name] = c
		}
		for _, w := range cols {
			g, ok := byName[w.name]
			if !ok {
				t.Errorf("%s.%s is missing", table, w.name)
				continue
			}
			if g.dataType != w.dataType {
				t.Errorf("%s.%s type = %s, plan says %s", table, w.name, g.dataType, w.dataType)
			}
			if g.nullable != w.nullable {
				t.Errorf("%s.%s nullable = %v, plan says %v", table, w.name, g.nullable, w.nullable)
			}
			delete(byName, w.name)
		}
		for extra := range byName {
			t.Errorf("%s.%s exists and is not in the plan", table, extra)
		}
	}

	// And nothing outside the plan.
	rows, err := pool.Query(ctx, `
		SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name <> 'schema_migrations'`)
	if err != nil {
		t.Fatal(err)
	}
	// ForEachRow returns rows.Err(): a prefix cannot see the eighth table, so a
	// truncated read must not pass as "nothing outside the plan".
	var n string
	if _, err := pgx.ForEachRow(rows, []any{&n}, func() error {
		if _, ok := want[n]; !ok {
			t.Errorf("table %q exists and is not in the plan", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func describeTable(ctx context.Context, t *testing.T, pool *pgxpool.Pool, table string) []col {
	t.Helper()
	rows, err := pool.Query(ctx, `
		SELECT column_name, data_type, is_nullable = 'YES'
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = $1
		ORDER BY ordinal_position`, table)
	if err != nil {
		t.Fatalf("describe %s: %v", table, err)
	}
	defer rows.Close()

	var out []col
	var c col
	if _, err := pgx.ForEachRow(rows, []any{&c.name, &c.dataType, &c.nullable}, func() error {
		out = append(out, c)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("table %s does not exist", table)
	}
	return out
}

// ---------------------------------------------------------------------------
// Criterion 6 — every foreign key names its ON DELETE
//
// Ruling 4 named one FK of the set, for the right reason. CANT-67 deletes
// MESSAGES on a timer, so the two that point at messages decide whether the
// sweep can run at all — and an unstated ON DELETE is a default nobody chose.
func TestEveryForeignKeyNamesItsOnDelete(t *testing.T) {
	ctx, pool := freshDB(t)

	// The plan's table, verbatim. It calls this set "all seven"; there are in
	// fact eight, because messages carries three FKs rather than two. The
	// extra one is messages.sender_device_id, and it is RESTRICT for the same
	// reason as the rest.
	want := map[string]string{
		"messages.author_id -> users":                           "RESTRICT",
		"messages.reply_to -> messages":                         "SET NULL",
		"attachments.message_id -> messages":                    "CASCADE",
		"devices.user_id -> users":                              "RESTRICT",
		"conversation_members.conversation_id -> conversations": "RESTRICT",
		"conversation_members.user_id -> users":                 "RESTRICT",
		"messages.conversation_id -> conversations":             "RESTRICT",
		"messages.sender_device_id -> devices":                  "RESTRICT",

		// CANT-28's six. RESTRICT throughout, and for a reason this table
		// already carries: a users or devices row that anything has authored
		// from cannot go away, so a credential pointing at one must not be the
		// thing that lets it. refresh_tokens.replaced_by is the odd one — it
		// points INTO its own table, and RESTRICT is what keeps a rotation
		// chain from being broken in the middle, which is precisely the
		// evidence CANT-29's reuse detection reads.
		"enrollment_tokens.user_id -> users":              "RESTRICT",
		"enrollment_tokens.redeemed_by_device -> devices": "RESTRICT",
		"enrollment_tokens.minted_by_device -> devices":   "RESTRICT",
		"refresh_tokens.device_id -> devices":             "RESTRICT",
		"refresh_tokens.replaced_by -> refresh_tokens":    "RESTRICT",
		"access_tokens.user_id -> users":                  "RESTRICT",
		"access_tokens.device_id -> devices":              "RESTRICT",

		// CANT-309: an account with uploads cannot be deleted from under the
		// handles that name it, the same rule 0007 states for credentials.
		"uploads.uploader -> users": "RESTRICT",

		// CANT-51: a registration is nothing without its device, and holds
		// nothing anybody authored.
		"push_tokens.device_id -> devices": "CASCADE",
	}

	rows, err := pool.Query(ctx, `
		SELECT src.relname, att.attname, tgt.relname,
		       CASE c.confdeltype
		           WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT'
		           WHEN 'c' THEN 'CASCADE'   WHEN 'n' THEN 'SET NULL'
		           WHEN 'd' THEN 'SET DEFAULT'
		       END
		FROM pg_constraint c
		JOIN pg_class src ON src.oid = c.conrelid
		JOIN pg_class tgt ON tgt.oid = c.confrelid
		JOIN pg_attribute att ON att.attrelid = c.conrelid AND att.attnum = c.conkey[1]
		WHERE c.contype = 'f' AND src.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	got := map[string]string{}
	var srcTable, srcCol, tgtTable, action string
	if _, err := pgx.ForEachRow(rows, []any{&srcTable, &srcCol, &tgtTable, &action}, func() error {
		got[fmt.Sprintf("%s.%s -> %s", srcTable, srcCol, tgtTable)] = action
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for fk, wantAction := range want {
		gotAction, ok := got[fk]
		if !ok {
			t.Errorf("foreign key %s is missing", fk)
			continue
		}
		if gotAction != wantAction {
			t.Errorf("%s is ON DELETE %s, plan says %s", fk, gotAction, wantAction)
		}
		delete(got, fk)
	}
	for fk, action := range got {
		t.Errorf("foreign key %s (ON DELETE %s) exists and is not in the plan", fk, action)
	}
}

// ---------------------------------------------------------------------------
// Criterion 1, structural half — the dedup constraint is where the plan says

func TestDedupConstraintIsOnAuthorAndClientID(t *testing.T) {
	ctx, pool := freshDB(t)

	var cols []string
	var name string
	err := pool.QueryRow(ctx, `
		SELECT c.conname, array_agg(a.attname ORDER BY k.ord)
		FROM pg_constraint c
		CROSS JOIN LATERAL unnest(c.conkey) WITH ORDINALITY AS k(attnum, ord)
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.attnum
		WHERE c.conrelid = 'messages'::regclass AND c.contype = 'u'
		  AND EXISTS (
		      SELECT 1 FROM pg_attribute x
		      WHERE x.attrelid = c.conrelid AND x.attnum = ANY (c.conkey) AND x.attname = 'client_id')
		GROUP BY c.oid, c.conname`).Scan(&name, &cols)
	if err != nil {
		t.Fatalf("no unique constraint covers client_id: %v", err)
	}
	if len(cols) != 2 || cols[0] != "author_id" || cols[1] != "client_id" {
		t.Errorf("dedup constraint is on %v, want (author_id, client_id) per ClientSend.client_id", cols)
	}

	// The NAME is load-bearing, not cosmetic: SendMessage's residual-race
	// retry matches on it (store.dedupConstraint), so a later migration that
	// names the constraint explicitly would leave the column assertion above
	// green while the retry silently stopped matching — and a racing send
	// would surface a raw 23505 to the caller instead of the winner's
	// ordinals.
	if name != dedupConstraint {
		t.Errorf("dedup constraint is named %q, but SendMessage retries on %q", name, dedupConstraint)
	}
}
