package store

// CANT-83 — THE table, and the only place a refusal acquires a wire code.
//
// Both transports have to produce the identical code for the identical cause.
// A refusal decided in a handler is a refusal that gets decided twice,
// differently, on the path nobody looks at — which is Invariant 2's failure
// class arriving through the back door, on the error path. So the decision
// lives here once, and errorcode_guard_test.go fails the build if any other
// file in this module so much as names a send code.
//
// The store returns *SendError. It is not a sentinel to be string-matched and
// not a second store-side enum to be translated: a translation table is
// precisely the second place the two transports could disagree.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/magos/catenary/internal/wire"
)

// The causes. Each one is a refusal this store can decide; the table below is
// total over them, and the guard test proves it stays that way.
//
// ErrNoClientID and ErrNotFound are in store.go and predate this file.
// ErrNoClientID HAS a row — see the table — because a claim of totality that
// quietly excludes one cause is not a claim worth making. ErrNotFound
// deliberately does not, and the table says why.
var (
	// ErrNotAMember is a send into a conversation the author is not in.
	ErrNotAMember = errors.New("store: not a member of this conversation")

	// ErrConversationNotFound WRAPS ErrNotFound rather than replacing it, so
	// callers already written against errors.Is(err, ErrNotFound) keep
	// working, and this file can still tell the two apart.
	//
	// It has to tell them apart. sentByKey returns a bare ErrNotFound when the
	// row that just won a dedup race cannot be re-read — an internal
	// inconsistency, not a conversation the sender named wrongly. Mapping
	// every ErrNotFound to conversation_not_found would report a server bug as
	// the sender's mistake.
	ErrConversationNotFound = fmt.Errorf("store: conversation not found: %w", ErrNotFound)

	// ErrMessageTooLarge is text over CATENARY_MAX_MESSAGE_BYTES.
	ErrMessageTooLarge = errors.New("store: message body is too large")

	// ErrTooManyAttachments is more than CATENARY_MAX_ATTACHMENTS. A separate
	// cause carrying the SAME code: the table is cause-to-code and not a
	// bijection, and the sender is told the one thing the wire can say.
	ErrTooManyAttachments = errors.New("store: too many attachments")

	// ErrUploadNotFound is an upload_id that does not resolve. The resolver is
	// CANT-48's under CANT-47's storage decision; the code exists on the wire
	// already, so the seam is named here rather than invented later.
	ErrUploadNotFound = errors.New("store: upload not found")

	// ErrUploadResolverContract is a resolver that returned a different number
	// of rows from the number of attachments it was asked about (CANT-85). That
	// is OUR bug — the resolver is server code — so it is never reported as the
	// sender's upload_not_found.
	ErrUploadResolverContract = errors.New("store: the upload resolver broke its contract")

	// ErrRateLimited is UNEMITTED BY THE SEND PATH. retry_after_sec travels end
	// to end and the vector server_error_rate_limited stays satisfied, but no
	// policy decides when a send raises it and no ticket on the board owns one.
	// The two emitters are POST /link-previews (CANT-322) and POST
	// /devices/enrollment (CANT-428), each with a limiter local to its endpoint
	// that sets RetryAfterSec itself; they read the code, retryable flag and
	// status from this row rather than naming them.
	//
	// The guard asserts the table is total over the causes the store can
	// PRODUCE, not that every ErrorCode is reachable, so this staying unemitted
	// is not a red build.
	ErrRateLimited = errors.New("store: rate limited")

	// ErrTargetNotFound is CANT-75's find-or-create direct naming a handle no
	// user has. Carries conversation_not_found: the direct conversation this
	// request asks for cannot be resolved, and never can be, because its other
	// party does not exist — the same reading conversation_not_found already
	// gives a stale id.
	ErrTargetNotFound = errors.New("store: find-or-create direct: target handle not found")

	// ErrTargetDeactivated is a find-or-create direct naming a handle whose
	// account is offboarded. SAME CODE AS ErrTargetNotFound, deliberately — the
	// table is cause-to-code and not a bijection (ErrTooManyAttachments already
	// shares message_too_large this way), and RedeemEnrollment already collapses
	// "unknown token" and "deactivated account" into one answer for the same
	// reason: among a small trusted group with authenticated senders, telling a
	// caller a handle exists but is offboarded is not a distinction this surface
	// owes finer than "there is no such conversation".
	ErrTargetDeactivated = errors.New("store: find-or-create direct: target account is deactivated")

	// ErrSelfDirect is a find-or-create direct naming the caller's own handle.
	// D4's direct conversation is a pair — "create" is one conversations row
	// PLUS TWO conversation_members rows — and a self-pair can supply only one
	// member row, so this is refused rather than built as a one-member direct
	// that would violate every reader downstream that assumes two. SAME CODE
	// AS THE OTHER TWO: the direct conversation this request names cannot exist,
	// for a third reason a caller cannot fix by retrying.
	ErrSelfDirect = errors.New("store: find-or-create direct: cannot open a direct conversation with yourself")
)

// SendError is what a refusal looks like leaving the store. It carries
// wire.ErrorCode itself rather than a store-side twin, because a twin needs a
// translation and a translation is a second decision.
type SendError struct {
	Code wire.ErrorCode

	// Retryable is the SERVER's judgement about whether re-sending the
	// identical frame could succeed. It travels with the code because the
	// client cannot work it out: only this side knows whether the refusal came
	// from the sender's input or from a hiccup underneath it.
	Retryable bool

	// RetryAfterSec is set only with rate_limited, and only once a policy
	// exists to set it.
	//
	// *int64 because ServerError.retry_after_sec is *int64. The plan's snippet
	// said *int, and an int here would need a conversion at the boundary —
	// which is the translation this type exists to not have.
	RetryAfterSec *int64

	// Cause is the underlying error, preserved so a log can say what actually
	// happened without the code having to carry it.
	Cause error

	// httpStatus is what a REST transport answers with. CANT-83's 2026-09-06
	// comment on CANT-75 already decided where this lives: on the row, next to
	// the code and retryable, because a REST handler mapping a wire.ErrorCode
	// to a status is the same second decision the guard bans everywhere but
	// this file. Read through the HTTPStatus method, which is nil-safe the way
	// Level and Wire already are — a REST call site treats *SendError as
	// possibly nil the same way a socket call site does.
	httpStatus int
}

func (e *SendError) Error() string {
	// A nil receiver is reachable only through a typed nil that escaped as an
	// interface, which the exported constructor now prevents. Guarded anyway:
	// a logger calling Error() on one should not take the process down.
	if e == nil {
		return "store: <nil *SendError>"
	}
	if e.Cause == nil {
		return fmt.Sprintf("store: send refused: %s (retryable=%t)", e.Code, e.Retryable)
	}
	return fmt.Sprintf("store: send refused: %s (retryable=%t): %v", e.Code, e.Retryable, e.Cause)
}

func (e *SendError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Wire is the refusal as a client sees it, and it is the ONLY way a
// wire.ServerError gets built from one.
//
// This method exists for the same reason Level does: a transport that
// translated a SendError itself would have to name a code for the case where
// there is nothing to translate, and that is a second decision about a code
// outside this file. The guard would have caught it, and it is better designed
// than caught.
//
// THE CAUSE IS DROPPED, DELIBERATELY. It is already on the log line the caller
// wrote, next to the ids that find the request again; a 500 body goes to a
// member's browser, and a database error string is not something to hand out
// there. `message` is the caller's, because only the transport knows which
// operation failed.
//
// A nil receiver answers `internal`, non-retryable — the same shape an
// unclassified failure gets, rather than an empty code that would fail the
// enum in every generated decoder.
func (e *SendError) Wire(message string) wire.ServerError {
	if e == nil {
		return wire.ServerError{
			Code:      wire.ErrorCodeInternal,
			Message:   message,
			Retryable: false,
		}
	}
	return wire.ServerError{
		Code:          e.Code,
		Message:       message,
		Retryable:     e.Retryable,
		RetryAfterSec: e.RetryAfterSec,
	}
}

// HTTPStatus is the status a REST transport writes for this refusal.
//
// IT LIVES HERE FOR THE SAME REASON Level DOES. A REST handler choosing a
// status per wire.ErrorCode itself would be naming a code outside this file —
// exactly the second decision errorcode_guard_test.go exists to forbid — so
// the status is decided once, on the row below, and read rather than derived
// at the transport.
//
// A nil receiver answers 500, the same shape an unclassified failure gets
// everywhere else in this file.
func (e *SendError) HTTPStatus() int {
	if e == nil || e.httpStatus == 0 {
		return http.StatusInternalServerError
	}
	return e.httpStatus
}

// Level is the level a refusal logs at, and it is a per-CODE decision, so it
// lives with the codes. `internal` is the server's fault and gets warn; every
// other code describes the sender's own input and gets info — a non-member send
// is not an incident.
//
// This method exists BECAUSE of the guard, and that is the guard working as
// intended rather than in spite of it. Choosing the level in messages.go would
// have meant naming wire.ErrorCodeInternal outside this file, which is a second
// decision about a code in precisely the place the ban exists to keep them out
// of. The pressure pointed at the right design.
func (e *SendError) Level() slog.Level {
	if e == nil || e.Code != wire.ErrorCodeInternal {
		return slog.LevelInfo
	}
	return slog.LevelWarn
}

// LogAttrs is what a refusal records about itself. The caller adds the ids.
//
// THE BODY IS NEVER HERE, at any level. D1 declines end-to-end encryption and
// names its mitigation as honesty about what the server can see; that honesty
// is worth less if a size refusal copies the message into a log with a
// different retention story than the message itself. The size, yes; the text,
// no — and SendError has no field that could carry it.
func (e *SendError) LogAttrs() []any {
	if e == nil {
		return nil
	}
	attrs := []any{"code", string(e.Code), "retryable", e.Retryable}
	if e.RetryAfterSec != nil {
		attrs = append(attrs, "retry_after_sec", *e.RetryAfterSec)
	}
	// EVERY internal carries its SQLSTATE and constraint name, retryable or not.
	//
	// The approved criterion said "a retryable internal also logs its SQLSTATE,
	// because transient is a claim somebody should be able to check after the
	// fact". That answers one question and was read as answering two. The
	// PERMANENT internals are the ones that most need diagnosing — a send that
	// will never succeed, refused for a reason the sender cannot see and the
	// operator cannot either — and they were the ones carrying the least. A
	// warn line reading `code=internal retryable=false` and three ids is not a
	// diagnosis, and there is no second place to look: this is the only line a
	// refusal writes.
	//
	// SQLSTATE and ConstraintName are structural identifiers. Neither can
	// contain a message body, which is what makes widening this safe rather
	// than a hole in D1's honesty argument.
	//
	// pgErr.Detail STAYS OUT, permanently and for a reason worth stating rather
	// than leaving to the shape of the code: on a CHECK violation Postgres
	// renders it as "Failing row contains (…)", and that row is the message.
	// Logging the cause wholesale would pull Detail in with it, which is why
	// neither the cause nor Detail is ever an attribute here.
	var pgErr *pgconn.PgError
	if e.Code == wire.ErrorCodeInternal && errors.As(e.Cause, &pgErr) {
		attrs = append(attrs, "sqlstate", pgErr.Code)
		if pgErr.ConstraintName != "" {
			attrs = append(attrs, "constraint", pgErr.ConstraintName)
		}
	}
	return attrs
}

// sendErrorRow is one row of the table: a cause, the code it gets, whether the
// server thinks the identical frame could succeed next time, and the HTTP
// status a REST transport answers with for it (CANT-75).
type sendErrorRow struct {
	cause     error
	code      wire.ErrorCode
	retryable bool
	status    int
}

// THE TABLE.
//
// Matched in order with errors.Is, so a wrapped cause resolves.
//
// There is no row for the bare ErrNotFound and there must not be one. That is
// what sends it to `internal`, which is correct: the only place the store
// returns a bare ErrNotFound on this path is sentByKey failing to re-read the
// winner of a dedup race, and that is our inconsistency rather than the
// sender's mistake. Adding a row for it would quietly relabel a server bug as
// conversation_not_found — so the ordering is not what protects that
// distinction, the absence of a row is.
//
// retryable is per cause, and it is false almost everywhere for one reason:
// the identical frame will fail identically. Membership, existence, size and
// upload resolution are all facts about the request, and re-sending it changes
// none of them. rate_limited is the exception, and internal is not a single
// cause at all — see internalSendError.
//
// conversation_not_found versus not_a_member LEAKS EXISTENCE, deliberately. A
// sender who is not a member learns that an id resolves. The wire defines both
// codes and CANT-18's Done-when requires not_a_member for a non-member send;
// collapsing them would tell a member of a deleted conversation the wrong
// thing. Among a small trusted group with authenticated senders that is the
// right trade, and it is written down here rather than discovered later.
var sendErrorTable = []sendErrorRow{
	{cause: ErrNotAMember, code: wire.ErrorCodeNotAMember, retryable: false, status: http.StatusForbidden},
	{cause: ErrConversationNotFound, code: wire.ErrorCodeConversationNotFound, retryable: false, status: http.StatusNotFound},
	{cause: ErrMessageTooLarge, code: wire.ErrorCodeMessageTooLarge, retryable: false, status: http.StatusRequestEntityTooLarge},
	{cause: ErrTooManyAttachments, code: wire.ErrorCodeMessageTooLarge, retryable: false, status: http.StatusRequestEntityTooLarge},
	{cause: ErrUploadNotFound, code: wire.ErrorCodeUploadNotFound, retryable: false, status: http.StatusNotFound},
	{cause: ErrRateLimited, code: wire.ErrorCodeRateLimited, retryable: true, status: http.StatusTooManyRequests},

	// CANT-75's find-or-create causes. All three carry conversation_not_found —
	// see the reasoning next to each var above — and 404 follows the code: the
	// direct conversation this request names does not exist and this call did
	// not create one.
	{cause: ErrTargetNotFound, code: wire.ErrorCodeConversationNotFound, retryable: false, status: http.StatusNotFound},
	{cause: ErrTargetDeactivated, code: wire.ErrorCodeConversationNotFound, retryable: false, status: http.StatusNotFound},
	{cause: ErrSelfDirect, code: wire.ErrorCodeConversationNotFound, retryable: false, status: http.StatusNotFound},

	// `internal`, and stated rather than reached by falling off the end of the
	// table. A missing client_id is OUR bug — every sending surface supplies
	// one and the wire requires it — so `internal` is the honest code here in
	// a way it would not be for an empty send, where the fault would be the
	// sender's and the plan declined to lie about it. Not retryable: the
	// identical frame is missing the identical key.
	{cause: ErrNoClientID, code: wire.ErrorCodeInternal, retryable: false, status: http.StatusInternalServerError},

	// Same standing as the row above: `internal`, stated, and unreachable
	// today. NotifyPayload is five fixed-width fields, on either of its two
	// shapes (CANT-92 widened it), and none of that combination can approach
	// the 8,000-byte cap — so this still fires only after somebody widens the
	// struct further, which is OUR bug and not the sender's, exactly as a
	// missing client_id is. Not retryable: the identical frame encodes the
	// identical payload.
	{cause: ErrNotifyTooLarge, code: wire.ErrorCodeInternal, retryable: false, status: http.StatusInternalServerError},

	// `internal`, stated, and the same standing again (CANT-85). A resolver that
	// returns more or fewer rows than it was asked about is server code that
	// answered the wrong question — not an upload the sender named wrongly, so
	// never upload_not_found. Not retryable: the identical frame reaches the
	// identical resolver.
	{cause: ErrUploadResolverContract, code: wire.ErrorCodeInternal, retryable: false, status: http.StatusInternalServerError},
}

// SendErrorFor is the single decision. Everything the store refuses goes
// through here, so there is exactly one answer per cause.
//
// EXPORTED because the guard makes it the only door. With the six send codes
// banned outside this file, a transport that needs to report a failure — a sync
// that errors, a receipt write that fails — has no way to name `internal` and
// no way to construct the refusal itself. That is the ban working as intended,
// and this is the door it leaves: hand it a cause, get back the decision.
//
// The same argument reaches one place further. A REST transport has to map a
// code to an HTTP status, and it cannot do that without naming codes either —
// so the status belongs on the row, in this file, when CANT-75 needs it. It is
// not added now because nothing consumes it yet; it is recorded on CANT-83 so
// CANT-75 does not rediscover it as a blocked build.
func SendErrorFor(err error) error {
	// RETURNS error, NOT *SendError, and that is the whole point of the
	// wrapper. A function returning a typed nil pointer as an interface value
	// produces a NON-NIL error, so the natural call site this doc invites —
	//
	//     func (h *handler) send(...) error { ...; return store.SendErrorFor(err) }
	//
	// would turn a successful send into a reported failure, and logging the
	// result would then call Error() on a nil receiver. Callers that want the
	// code, retryable or retry_after_sec use errors.As, which is how a typed
	// error is read in Go anyway.
	se := sendErrorFor(err)
	if se == nil {
		return nil
	}
	return se
}

// sendErrorFor is the decision itself. Unexported, because inside this package
// every call site already knows its error is non-nil and wants the struct.
func sendErrorFor(err error) *SendError {
	if err == nil {
		return nil
	}

	// Already classified — a nested call that decided, wrapped on the way out.
	// Returned unchanged rather than re-decided, so a code cannot be
	// overwritten by a caller further up.
	var se *SendError
	if errors.As(err, &se) {
		return se
	}

	for _, row := range sendErrorTable {
		if errors.Is(err, row.cause) {
			return &SendError{Code: row.code, Retryable: row.retryable, Cause: err, httpStatus: row.status}
		}
	}
	return internalSendError(err)
}

// internalSendError is the table's last row, and the only one that reads the
// error rather than matching it. `internal` is not one cause: a transient
// failure underneath us is retryable and everything else is not. 500 either
// way — a REST caller cannot tell a retryable internal from a permanent one by
// status, and retryable already travels on the body.
func internalSendError(err error) *SendError {
	return &SendError{Code: wire.ErrorCodeInternal, Retryable: isTransient(err), Cause: err,
		httpStatus: http.StatusInternalServerError}
}

// IsTransient is isTransient, exported for the hub's retry of a fan-out load
// (CANT-107). The reasoning below is written for a retried `send`, where
// client_id makes a repeat safe; a fan-out load is a read, where a repeat can
// at worst read again, so the same liberal classification is safe for the
// same reason. It classifies context.Canceled as transient ON PURPOSE (see
// below), so a caller running on a context that a shutdown cancels checks
// that context BEFORE consulting this — the hub does — or it will retry a
// cancellation until its budget is spent.
func IsTransient(err error) bool { return isTransient(err) }

// IsInternalCode reports whether a code READ OFF THE WIRE is `internal`. It is
// the door for a reader, as SendErrorFor is the door for a producer (CANT-123,
// asked and settled 2026-09-19).
//
// The guard in errorcode_guard_test.go bans naming a send code anywhere but
// this file, comparisons included, because a handler comparing codes is making
// the table's decision a second time. A CLIENT comparing one is not deciding
// anything — the server already did — but the guard cannot tell the two apart,
// and teaching it to would cost it the bluntness that makes it worth having.
// CANT-31's record §4 has every client treat a close preceded by
// error{internal} differently from every other code (reconnect at maximum
// backoff, and never terminal, because isTransient below biases `retryable`
// toward true), so the reference client has to ask. It asks here, and the
// constant stays named in one file.
//
// One code, not a general CodeIs(a, b): a reader that needed to distinguish
// two SEND codes from each other would be a real second decision, and should
// meet the guard.
func IsInternalCode(code wire.ErrorCode) bool { return code == wire.ErrorCodeInternal }

// isTransient reports whether re-running the identical statement could
// plausibly succeed.
//
// Being liberal here is safe, and that is a property of THIS operation rather
// than of Postgres clients generally: client_id deduplicates, so a retry of a
// send that did in fact commit returns the original ack instead of a second
// message. "Did it land?" does not need answering, which is what makes the
// whole class safe to call retryable rather than sloppy.
//
// The asymmetry runs one way and it decides every close call below. Reporting a
// transient failure as permanent parks a real message at `failed` forever.
// Reporting a permanent failure as transient costs a retry the client was going
// to back off from anyway. So where a case is genuinely unclear, it is
// transient.
func isTransient(err error) bool {
	// Context first, because context.DeadlineExceeded satisfies net.Error and
	// would otherwise be classified three branches down by accident.
	//
	// BOTH are transient, and Canceled is the one that took an argument.
	// A cancel has two possible authors and the flag is only ever read by one
	// of them. If the CLIENT cancelled, its socket is gone and nobody observes
	// what we set. If the SERVER cancelled — a drain, a shutdown — the client
	// is alive and listening, and `false` marks a perfectly good message failed
	// forever, which is the outcome the paragraph above exists to prevent. True
	// is therefore right-or-unobserved in both cases and false is
	// wrong-or-unobserved, so the asymmetry buys nothing.
	//
	// pgx normalises a mid-query cancel to a bare context.Canceled, so this
	// branch is reached in practice and not only in theory —
	// TestTerminatedBackendIsClassifiedTransient's sibling probe showed it
	// arriving as *errors.errorString, which is context.Canceled itself.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	// A PgError means the server considered the statement and answered. If it
	// is not one of the classes below, that answer was a decision and
	// re-sending sends the identical statement — so this RETURNS rather than
	// falling through to the connection-shaped branches, which would otherwise
	// rescue a permanent refusal.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Severity cuts across class, so it is tested first. pgx CLOSES the
		// connection on a FATAL, so whatever happens next happens on a fresh
		// one — which is the definition of worth retrying.
		//
		// SeverityUnlocalized when the server offers it: Severity is
		// translated under a non-English lc_messages and "FATAL" would then
		// silently never match.
		// This deliberately catches CONNECT-time failures too, which arrive as
		// a *pgconn.ConnectError wrapping a PgError — measured: a nonexistent
		// database gives 3D000 at FATAL. A wrong DSN never fixes itself, so
		// calling it transient is arguably generous. It is the right side of
		// the asymmetry anyway: a misconfiguration fails EVERY send, and an
		// outbox that holds until an operator fixes it is a better outcome
		// than one that marks every message failed on the way past.
		switch sev := firstNonEmpty(pgErr.SeverityUnlocalized, pgErr.Severity); sev {
		case "FATAL", "PANIC":
			return true
		}

		// 40001 serialization failure, 40P01 deadlock. Deadlock is not
		// hypothetical here: this file's lock-order comment exists because two
		// writers taking the row locks in opposite orders deadlock, and
		// Postgres resolves that by aborting somebody's send.
		if pgErr.Code == "40001" || pgErr.Code == "40P01" {
			return true
		}

		// 54000 program limit exceeded — the one failure position 12's notify
		// ADDS to this path. PreCommit_Notify raises it at commit, "too many
		// notifications in the NOTIFY queue", when the instance-wide queue is
		// full: a listener alive and not reading, in ANY database on the
		// shared Postgres, which this repository cannot see coming. That is a
		// not-now condition, and reporting it permanent would park a real
		// message at `failed` because of somebody else's wedged process. The
		// same code covers genuinely permanent limits — an index row over
		// size — and that is the wasted retry the asymmetry above accepts.
		// The CODE rather than class 54: 54001 (statement too complex) and
		// 54023 (too many arguments) are decisions about the statement, and
		// re-sending it changes nothing.
		if pgErr.Code == "54000" {
			return true
		}

		// Three classes, all of them "not now" rather than "not ever":
		//
		//   08  connection exception.
		//   53  insufficient resources — 53300 too many connections, 53200 out
		//       of memory, 53100 disk full. A restart or a quieter minute
		//       fixes every one of them.
		//   57  operator intervention — 57P01 admin shutdown, 57P02 crash
		//       shutdown, 57P03 cannot connect now, 57014 query cancelled.
		//
		// Class 57 is the one this file got wrong first. `pg_terminate_backend`
		// against the sending connection — which is how criterion 10 tests a
		// real drop — makes the NEXT statement return 57P01 at FATAL severity,
		// not a class 08 and not a bare connection error. Classifying that
		// permanent would have failed criterion 10's own test. 57014 arrives at
		// ERROR severity rather than FATAL, so the severity rule above does not
		// cover it and the class rule has to.
		for _, class := range [...]string{"08", "53", "57"} {
			if strings.HasPrefix(pgErr.Code, class) {
				return true
			}
		}
		return false
	}

	// A CLOSED POOL never dialled. This is the least ambiguous case in the
	// function — no statement was sent, nothing can have committed, and a
	// retry against a fresh pool succeeds — and it arrives carrying nothing
	// the branches below can see: puddle returns a plain errors.New, so there
	// is no PgError, no SafeToRetry, no io.EOF and no net.Error, and every
	// other branch declines. It was classified PERMANENT until CANT-83's
	// review caught it.
	//
	// It becomes reachable the moment CANT-22 lands. http.Server.Shutdown does
	// not wait for hijacked connections, so `defer pool.Close()` in main fires
	// while socket handlers are still inside SendMessage: every send in flight
	// during an ordinary deploy would come back not-retryable, and a client
	// outbox reading that flag marks each one failed forever. That is the
	// outcome the context.Canceled ruling was decided to prevent, arriving one
	// branch earlier.
	if errors.Is(err, puddle.ErrClosedPool) {
		return true
	}

	// Nothing reached the server, so nothing can have committed. Deliberately
	// narrow in pgx — it reports only the case it can prove — which is why it
	// is one branch of several rather than the whole test. It is what catches
	// the COMMIT that follows a terminated backend, which surfaces as
	// pgconn's connLockError with no PgError attached.
	if pgconn.SafeToRetry(err) {
		return true
	}

	// A dropped connection often carries no PgError at all: pgx surfaces it as
	// io.EOF, a net.Error, or a closed-connection error. This is also the
	// branch that catches a refused connection, which arrives as a
	// *pgconn.ConnectError wrapping a net.Error.
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
