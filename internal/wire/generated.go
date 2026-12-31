// Code generated from schema/catenary.wire.v1.schema.json. DO NOT EDIT.
//
// Regenerate with `npm run gen` from web/. Wire version 1.
// Editing this file by hand makes it a hand-written file with extra steps,
// and `npm run gen:check` will fail in CI the moment you do.
// See IDEA-27 (R4).

package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// WireVersion is the schema version this package was generated from.
const WireVersion = 1

// decodeSide is which side of the wire a decode runs on (CANT-177). It changes
// only how a client-open enum is checked: the server refuses a value this
// schema version does not define, and a client decodes it to the sentinel
// "unknown" and reports it once. Every other constraint is the same on both.
type decodeSide uint8

const (
	// sideServer is the strict decode: every exported entrypoint without
	// AsClient in its name, and every UnmarshalJSON.
	sideServer decodeSide = iota
	// sideClient is the decode behind DecodeServerFrameAsClient and
	// DecodeNamedAsClient.
	sideClient
)

// The client-side report, once per (enum, raw) per process, as TypeScript and
// Dart do it — a busy thread would otherwise print the same line hundreds of
// times. The hook is read and written under the same mutex as the seen-set,
// because the server links this package too and tests swap the hook.
var (
	unknownMu   sync.Mutex
	unknownSeen = map[[2]string]bool{}
	onUnknown   = defaultOnUnknown
)

func defaultOnUnknown(message string) { slog.Default().Warn(message) }

// SetOnUnknownWireValue sets where a client-side decode reports a value this
// schema version does not define. The default is slog.Default().Warn; nil
// restores it. Each (enum, value) pair is reported once per process.
func SetOnUnknownWireValue(fn func(message string)) {
	if fn == nil {
		fn = defaultOnUnknown
	}
	unknownMu.Lock()
	onUnknown = fn
	unknownMu.Unlock()
}

// reportUnknown reports one undefined value, the first time it is seen. The
// hook is read under the mutex and called outside it, so a hook that decodes
// cannot deadlock. The text is TypeScript's, with no server-version suffix:
// this package has no SetServerWireVersion.
func reportUnknown(enumName, raw string) {
	unknownMu.Lock()
	key := [2]string{enumName, raw}
	if unknownSeen[key] {
		unknownMu.Unlock()
		return
	}
	unknownSeen[key] = true
	fn := onUnknown
	unknownMu.Unlock()
	fn(fmt.Sprintf("wire: %s: unknown value %s decoded as unknown (client wire_version %d)", enumName, jsonQuote(raw), WireVersion))
}

// jsonQuote is JSON.stringify on a string, so the report reads as TypeScript's
// does: no HTML escaping, which encoding/json does by default.
func jsonQuote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// DecodeError is a frame that does not match the schema. It carries the JSON
// path, so a failure names the field rather than the frame.
type DecodeError struct {
	Path string
	Msg  string
}

func (e *DecodeError) Error() string { return "wire: " + e.Path + ": " + e.Msg }

func badf(path, format string, args ...any) error {
	return &DecodeError{Path: path, Msg: fmt.Sprintf(format, args...)}
}

// decodeErr renders an encoding/json failure as a DecodeError with a path.
//
// A raw UnmarshalTypeError names the SHADOW struct, which is an anonymous type
// with every field and tag spelled out — fourteen of them on Message. The field
// and the expected type are the useful part, and they are what TS and Dart
// report. A DecodeError coming back from a nested decode already carries its
// own path and is passed through untouched.
func decodeErr(p string, err error) error {
	var de *DecodeError
	if errors.As(err, &de) {
		return de
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		if te.Field != "" {
			return badf(p+"."+te.Field, "expected %s, got %s", te.Type, te.Value)
		}
		return badf(p, "expected %s, got %s", te.Type, te.Value)
	}
	return badf(p, "%s", err)
}

// oneOf reports whether s is in allowed. Used by inline enums, which have no
// named type to hang a Valid method on.
func oneOf(s string, allowed []string) bool {
	for _, a := range allowed {
		if s == a {
			return true
		}
	}
	return false
}

// A per-conversation, server-assigned, strictly monotonic message ordinal, starting at
// 1. Dense within a conversation for every member: if you can see seq 4 and seq 6 you
// may assume seq 5 exists and you are missing it. This is the number the UI reasons
// about — ordering, `first_unread_seq`, the "N NEW" rule.
//
// UPPER BOUND IS DELIBERATE. The natural type is int64 and Postgres will hand out
// int64, but JSON numbers land in a JavaScript double, which stops being an exact
// integer past 2^53-1 (9007199254740991). A seq above that silently rounds in the web
// client and does not in Dart or Go — the same class of bug as the non-portable
// waveform seed already recorded on IDEA-23, and far more dangerous because it
// corrupts ordering rather than pixels. 2^53 messages in one conversation is not
// reachable, so the bound costs nothing and removes the failure mode. Anything that
// could genuinely exceed it must be a string, not a number.
type Seq = int64

// checkSeq enforces the schema's constraints on a Seq.
func checkSeq(v int64, p string) error {
	if v < 1 {
		return badf(p, "Seq must be >= 1, got %v", v)
	}
	if v > 9007199254740991 {
		return badf(p, "Seq must be <= 9007199254740991, got %v", v)
	}
	return nil
}

// A SERVER-GLOBAL, server-assigned, strictly monotonic cursor over the whole message
// log. Each account reads it as a cursor into the subset it is allowed to see. This is
// the ONLY thing `GET /sync?after=N` takes.
//
// WHY THIS EXISTS, since IDEA-23 named only one sequence: `seq` is scoped per
// conversation, so a single scalar `after=N` is not well-defined across conversations,
// and a client returning from six hours offline needs to catch up on all of them —
// including conversations it has never seen, which by definition are absent from any
// per-conversation cursor map it holds. A cursor vector solves the first problem and
// not the second, and it grows without bound. One global ordinal solves both and stays
// a single integer per device.
//
// ONE COUNTER, NOT ONE PER ACCOUNT. An earlier draft of this text said
// “account-global”, which reads as a per-account counter and contradicts the sparsity
// rule below — a per-account counter would be dense. Ratified as path A on IDEA-27,
// 2026-08-17.
//
// Gaps are normal and carry no information: an account observes only the rows of
// conversations it belongs to, so its observed log_seq values are sparse. Never treat
// a gap as a missing message. `seq` is dense, `log_seq` is not; that is the whole
// division of labour between them.
//
// NORMATIVE — WITHIN ONE CONVERSATION, ASCENDING `log_seq` IMPLIES ASCENDING `seq`. A
// client discovers messages by `log_seq` and orders them by `seq`; if the two ever
// disagree it applies a conversation out of order. This forbids the obvious
// implementation. A `bigserial` assigns at INSERT, not at COMMIT, so a transaction
// holding 100 can commit after one holding 101, and a reader whose cursor has already
// passed 101 never sees 100 again — silent, permanent loss of a delivered message.
// Assign both ordinals from a single-row counter with `UPDATE … RETURNING` inside the
// inserting transaction, so the row lock makes assignment order and commit order the
// same order.
//
// 0 means “I have nothing”, so a fresh device syncs with `after=0`.
type LogSeq = int64

// checkLogSeq enforces the schema's constraints on a LogSeq.
func checkLogSeq(v int64, p string) error {
	if v < 0 {
		return badf(p, "LogSeq must be >= 0, got %v", v)
	}
	if v > 9007199254740991 {
		return badf(p, "LogSeq must be <= 9007199254740991, got %v", v)
	}
	return nil
}

// Lowercase hyphenated UUID. Lowercase is normative: these are compared as strings in
// caches and idempotency keys, and a client that sends uppercase would defeat
// deduplication.
type Uuid = string

var UuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// checkUuid enforces the schema's constraints on a Uuid.
func checkUuid(v string, p string) error {
	if !UuidPattern.MatchString(v) {
		return badf(p, "Uuid must match %s, got %q", `^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, v)
	}
	return nil
}

// RFC 3339, UTC, exactly three fractional digits, literal Z. The pattern is enforced
// rather than advisory because `2026-08-17T04:22:01Z` and
// `2026-08-17T04:22:01.193000Z` both parse fine in all three languages and then sort
// differently as strings.
type Timestamp = string

var TimestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$`)

// checkTimestamp enforces the schema's constraints on a Timestamp.
func checkTimestamp(v string, p string) error {
	if !TimestampPattern.MatchString(v) {
		return badf(p, "Timestamp must match %s, got %q", `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$`, v)
	}
	return nil
}

// A credential, always exactly 43 characters of the unpadded base64url alphabet.
// Refresh, access and bot tokens are 32 bytes from a CSPRNG rendered base64url WITHOUT
// padding. An enrollment token, the one a person may have to type, is drawn uniformly
// from a CSPRNG over the 56 characters left when `O`, `o`, `0`, `I`, `l`, `1`, `-` and
// `_` are taken out (about 250 bits, CANT-448). A client MUST NOT rely on that
// narrower set: tokens issued earlier use the whole alphabet, and the pattern is the
// contract.
//
// THE ENCODING IS NORMATIVE, AND THE REASON IS THE TRANSPORT. CANT-28 ruling 1 puts
// the access token on `Sec-WebSocket-Protocol`, because that is the only request
// header `new WebSocket(url, protocols)` lets a browser set. That header carries RFC
// 6455 subprotocol names, and each of those is an RFC 7230 `token`: `/` and `=` are
// NOT legal characters in one, and an intermediary is entitled to reject or mangle a
// value that contains them. (`+` is legal, which is why this is stated as an alphabet
// rather than as a list of characters to avoid — a rule of thumb that got `+` wrong
// would pass a token carrying `/`.) Standard base64 produces `+` and `/`, and padded
// output adds `=`; base64url's `-` and `_` sidestep the question, so a single encoding
// serves every shape and the socket needs no second form of the same secret.
//
// ONE LENGTH AND ONE PATTERN FOR ALL FOUR. A shape-specific length would say which
// kind of credential a string is to anyone who saw one. The enrollment token's
// narrower alphabet makes its kind very likely to be guessed from the string; that is
// accepted, so that a person can read it.
//
// Enforced rather than advisory, for the same reason `Uuid`'s pattern is: a client
// that padded or truncated a token is refused here, in every generated decoder, rather
// than at the far end of a handshake in a browser console.
type Token = string

var TokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// checkToken enforces the schema's constraints on a Token.
func checkToken(v string, p string) error {
	if !TokenPattern.MatchString(v) {
		return badf(p, "Token must match %s, got %q", `^[A-Za-z0-9_-]{43}$`, v)
	}
	return nil
}

// D4: everything is a conversation. `direct` is two members, `group` is any number,
// and `self` is exactly one: the person it belongs to. None of them is a distinct
// entity. Adding a third member to a direct conversation promotes it to `group` and is
// a row insert plus this field changing, never a migration. A `self` conversation
// never gains a member and is never promoted: nothing in the server adds one. THIS
// ENUM STAYS CLIENT-OPEN (`x-catenary-client-open: true`): a client that does not know
// a value decodes it to the `unknown` sentinel and renders it as `group`, which is how
// a build that predates `self` draws one, and `x-wire-version` stays 1 (CANT-74).
type ConversationKind string

const (
	ConversationKindDirect ConversationKind = "direct"
	ConversationKindGroup  ConversationKind = "group"
	ConversationKindSelf   ConversationKind = "self"
)

// Valid reports whether v is a value this schema version defines.
func (v ConversationKind) Valid() bool {
	switch v {
	case ConversationKindDirect, ConversationKindGroup, ConversationKindSelf:
		return true
	}
	return false
}

// checkConversationKind rejects a value this schema version does not define.
func checkConversationKind(v ConversationKind, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "direct|group|self", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v ConversationKind) IsUnknown() bool { return v == "unknown" }

// clientConversationKind is checkConversationKind on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientConversationKind(v ConversationKind) ConversationKind {
	if v.Valid() {
		return v
	}
	reportUnknown("ConversationKind", string(v))
	return "unknown"
}

// What kind of account an author is: `person`, or `bot`, a service account that posts
// through a bot token and reads by polling `/sync` (CANT-73). A bot is an author like
// any other (`Message.author_id` names a User), so the kind is a label on the account
// and changes nothing about how a message is stored or delivered. ABSENT MEANS
// `person`, and the server emits `kind` ONLY for a bot, so every `User` a person has
// ever been served as is byte-identical. THIS ENUM IS CLIENT-OPEN
// (`x-catenary-client-open: true`, computed by the generator because it is reachable
// from `SyncResponse`): a client that does not know a value decodes it to the
// `unknown` sentinel and renders it as `person`, because absent already means `person`
// and an unknown kind claims nothing more. `x-wire-version` stays 1 (CANT-74). A
// client may use `bot` to label the author and to draw no typing indicator and no read
// affordance for it; the wire itself carries no such rule.
type UserKind string

const (
	UserKindPerson UserKind = "person"
	UserKindBot    UserKind = "bot"
)

// Valid reports whether v is a value this schema version defines.
func (v UserKind) Valid() bool {
	switch v {
	case UserKindPerson, UserKindBot:
		return true
	}
	return false
}

// checkUserKind rejects a value this schema version does not define.
func checkUserKind(v UserKind, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "person|bot", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v UserKind) IsUnknown() bool { return v == "unknown" }

// clientUserKind is checkUserKind on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientUserKind(v UserKind) UserKind {
	if v.Valid() {
		return v
	}
	reportUnknown("UserKind", string(v))
	return "unknown"
}

// The server-authoritative half of the message lifecycle from IDEA-23, and the ONLY
// states that ever cross the wire.
//
// `state` IS PER READER, AND ITS SUBJECT CHANGES WITH AUTHORSHIP. For a message you
// did not write it describes YOU: `delivered` while it is being served to you, `read`
// once your own receipt has passed it. For a message you wrote it describes EVERYONE
// ELSE: `sent` until another member's receipt has passed it, `read` after — and never
// `delivered`, because nothing between "written" and "somebody has read it" is stored.
// D1 declined delivery receipts, so a third rung on your own message would be a claim
// this server cannot keep. Read the count in `Message.read_by` for the fraction under
// that word. ON A MESSAGE YOU WROTE the server derives the two from one count, so they
// cannot disagree; on a message you did not write they are INDEPENDENT — `state` comes
// from your own receipt and `read_by` from everyone's, so `delivered` with a high
// `read_by` is ordinary and means the room has read something you have not. Either way
// a client renders both and reconciles neither.
//
// The full ladder the UI renders is `sending → sent → delivered → read`, plus `queued`
// and `failed`. `sending`, `queued` and `failed` are client-local: they describe a
// message's relationship to its own outbox, the server has no opinion on them, and a
// client that put them in a frame would be reporting its own state as fact. Keeping
// them out of this enum is what stops that being expressible.
//
// Generated clients therefore get this enum for decoding and are expected to widen it
// locally — see the `ClientDeliveryState` note in the generated output.
//
// FRESHNESS, AND THERE ARE THREE CASES. `/sync` pages on `log_seq` and a message a
// client has already been served is never on a later page, so a held message's state
// is not refreshed by catching up. (1) On a message you wrote, `state` and `read_by`
// are as of the page or frame that carried it; THE SOCKET RE-EMITS THE MESSAGE TO YOU,
// AS A `message` FRAME WITH THE SAME ID, WHENEVER THE COUNT MOVES — when another
// member's receipt passes it, when a member who had read it is DEACTIVATED, and when
// that member is REACTIVATED (CANT-92 for the receipt; CANT-140 ruling 1 gave the
// other two the same re-emission) — so a connected client tracks all three, within the
// cap below, and only the author is ever re-emitted to. THE LADDER IS NOT MONOTONE ON
// A MESSAGE YOU WROTE, AND A LATER SERVE MAY CARRY A LOWER RUNG. `state` there is
// derived from the same count `read_by` is — `read` iff more than one active member
// has read it, `sent` otherwise — and since CANT-135 that count excludes a member who
// has been deactivated. So deprovisioning the one other person who had read your
// message takes it from `read` back to `sent`, and the re-emission is what tells you.
// THE LATEST SERVE IS AUTHORITATIVE: a client reconciles by taking what the server
// last said and never by keeping the highest rung it has seen, because the server is
// the trust boundary and this enum is its half of the lifecycle. Reversing the
// deactivation restores the count and the rung, and re-emits again. THE OFFLINE
// WINDOW, WHICH IS THE RECEIPT'S OWN AND WAS ACCEPTED KNOWINGLY: a client that was
// offline for the event is not told by its catch-up, because a catch-up never
// re-serves a held message, and it holds the old rung until it bootstraps. For a
// receipt the held rung is below the truth; for a deactivation it is ABOVE it — a
// `read` the server no longer backs — so until that bootstrap one of your devices can
// hold `read` while a device enrolled meanwhile bootstraps `sent`. A BOOTSTRAP IS HOW
// A CLIENT LEARNS WHAT NO RE-EMISSION REACHED, and it is also how a client acquires a
// lower rung; neither is a defect. THE RE-EMISSION IS CAPPED: a receipt, a
// deactivation or a reactivation whose span covers more of your own messages than the
// cap re-emits only the newest ones in it, live — and a deactivation's span is the
// person's whole read history in the room, `(0, read_seq]`, so the cap bites there far
// more often than on a receipt; the rest of the span is not lost, it is simply not
// refreshed until your next full bootstrap, the same as if you had been offline. FOR A
// DEACTIVATION OR A REACTIVATION THE CAP IS ONE BUDGET ACROSS EVERY ROOM YOU SHARE
// WITH THAT PERSON, NOT ONE PER ROOM (CANT-146): the act raises one receipt per room,
// they are served in an order a client cannot rely on, and once the budget is spent a
// room reached later gets NO live re-emission for you, however small the span in it —
// so after a deactivation or a reactivation a connected client cannot take the absence
// of a re-emission as the count being unchanged, and only a bootstrap is
// authoritative. (2) On a message you did NOT write, `state` is as of your own
// device's last page — your other devices' receipts do not refresh it, so a thread you
// read on your phone still reads `delivered` on your laptop. (3)
// `Conversation.first_unread_seq` is the exception and is refreshed on every page that
// carries the conversation, which a receipt from any of your own devices now causes.
type DeliveryState string

const (
	DeliveryStateSent      DeliveryState = "sent"
	DeliveryStateDelivered DeliveryState = "delivered"
	DeliveryStateRead      DeliveryState = "read"
)

// Valid reports whether v is a value this schema version defines.
func (v DeliveryState) Valid() bool {
	switch v {
	case DeliveryStateSent, DeliveryStateDelivered, DeliveryStateRead:
		return true
	}
	return false
}

// checkDeliveryState rejects a value this schema version does not define.
func checkDeliveryState(v DeliveryState, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "sent|delivered|read", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v DeliveryState) IsUnknown() bool { return v == "unknown" }

// clientDeliveryState is checkDeliveryState on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientDeliveryState(v DeliveryState) DeliveryState {
	if v.Valid() {
		return v
	}
	reportUnknown("DeliveryState", string(v))
	return "unknown"
}

// Lifecycle of the async Whisper job (R3/IDEA-26) that writes the finished transcript
// back onto the ATTACHMENT it belongs to.
//
// AN EARLIER DRAFT OF THIS TEXT SAID the job writes `transcript_text` back onto the
// MESSAGE row. That was wrong and it named the wrong write target. `Transcript` hangs
// off `VoiceAttachment`, and a message may carry more than one voice note —
// `Message.attachments` has no `maxItems` — so a per-message column cannot hold two
// transcripts, and the second job to finish would silently replace the first while
// `word_count` and `segments`, which are per attachment, went on describing different
// audio. Corrected on CANT-13, 2026-09-02, when the initial schema settled where each
// field lives: the authoritative copy is per attachment, and the server keeps a
// denormalised copy of the text on the message row for CANT-59's single full-text
// index, which nothing reads to serve a message.
type TranscriptState string

const (
	TranscriptStatePending TranscriptState = "pending"
	TranscriptStateReady   TranscriptState = "ready"
	TranscriptStateFailed  TranscriptState = "failed"
)

// Valid reports whether v is a value this schema version defines.
func (v TranscriptState) Valid() bool {
	switch v {
	case TranscriptStatePending, TranscriptStateReady, TranscriptStateFailed:
		return true
	}
	return false
}

// checkTranscriptState rejects a value this schema version does not define.
func checkTranscriptState(v TranscriptState, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "pending|ready|failed", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v TranscriptState) IsUnknown() bool { return v == "unknown" }

// clientTranscriptState is checkTranscriptState on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientTranscriptState(v TranscriptState) TranscriptState {
	if v.Valid() {
		return v
	}
	reportUnknown("TranscriptState", string(v))
	return "unknown"
}

// A duration or offset in whole milliseconds.
//
// NO FLOATING-POINT NUMBER APPEARS ANYWHERE IN THIS PROTOCOL, and this type is why.
// JSON has a single number type; Dart has two. A `number`-typed field holding `0`
// decodes to Dart `double 0.0` and re-encodes as `0.0`, which is not what TypeScript
// or Go emit for the same field — so a value that survived a round trip in two
// languages would not survive it in the third, and the conformance vectors would fail
// on a difference with no bug behind it. Worse, the workaround (compare numbers
// loosely) would have hidden real precision differences too.
//
// Milliseconds as integers are exact everywhere, sort correctly, and are what a media
// pipeline already works in. The cost is that clients format for display, which they
// were doing anyway — nothing renders a raw duration.
type DurationMs = int64

// checkDurationMs enforces the schema's constraints on a DurationMs.
func checkDurationMs(v int64, p string) error {
	if v < 0 {
		return badf(p, "DurationMs must be >= 0, got %v", v)
	}
	if v > 9007199254740991 {
		return badf(p, "DurationMs must be <= 9007199254740991, got %v", v)
	}
	return nil
}

// The four source types the canvas's replies section renders.
type ReplyRefKind string

const (
	ReplyRefKindText  ReplyRefKind = "text"
	ReplyRefKindVoice ReplyRefKind = "voice"
	ReplyRefKindImage ReplyRefKind = "image"
	ReplyRefKindLink  ReplyRefKind = "link"
)

// Valid reports whether v is a value this schema version defines.
func (v ReplyRefKind) Valid() bool {
	switch v {
	case ReplyRefKindText, ReplyRefKindVoice, ReplyRefKindImage, ReplyRefKindLink:
		return true
	}
	return false
}

// checkReplyRefKind rejects a value this schema version does not define.
func checkReplyRefKind(v ReplyRefKind, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "text|voice|image|link", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v ReplyRefKind) IsUnknown() bool { return v == "unknown" }

// clientReplyRefKind is checkReplyRefKind on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientReplyRefKind(v ReplyRefKind) ReplyRefKind {
	if v.Valid() {
		return v
	}
	reportUnknown("ReplyRefKind", string(v))
	return "unknown"
}

type TypingState string

const (
	TypingStateStart TypingState = "start"
	TypingStateStop  TypingState = "stop"
)

// Valid reports whether v is a value this schema version defines.
func (v TypingState) Valid() bool {
	switch v {
	case TypingStateStart, TypingStateStop:
		return true
	}
	return false
}

// checkTypingState rejects a value this schema version does not define.
func checkTypingState(v TypingState, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "start|stop", string(v))
	}
	return nil
}

type ErrorCode string

const (
	ErrorCodeUnauthorized           ErrorCode = "unauthorized"
	ErrorCodeWireVersionUnsupported ErrorCode = "wire_version_unsupported"
	ErrorCodeRateLimited            ErrorCode = "rate_limited"
	ErrorCodeNotAMember             ErrorCode = "not_a_member"
	ErrorCodeConversationNotFound   ErrorCode = "conversation_not_found"
	ErrorCodeMessageTooLarge        ErrorCode = "message_too_large"
	ErrorCodeUploadNotFound         ErrorCode = "upload_not_found"
	ErrorCodeInternal               ErrorCode = "internal"
)

// Valid reports whether v is a value this schema version defines.
func (v ErrorCode) Valid() bool {
	switch v {
	case ErrorCodeUnauthorized, ErrorCodeWireVersionUnsupported, ErrorCodeRateLimited, ErrorCodeNotAMember, ErrorCodeConversationNotFound, ErrorCodeMessageTooLarge, ErrorCodeUploadNotFound, ErrorCodeInternal:
		return true
	}
	return false
}

// checkErrorCode rejects a value this schema version does not define.
func checkErrorCode(v ErrorCode, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "unauthorized|wire_version_unsupported|rate_limited|not_a_member|conversation_not_found|message_too_large|upload_not_found|internal", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v ErrorCode) IsUnknown() bool { return v == "unknown" }

// clientErrorCode is checkErrorCode on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientErrorCode(v ErrorCode) ErrorCode {
	if v.Valid() {
		return v
	}
	reportUnknown("ErrorCode", string(v))
	return "unknown"
}

// Why a session must catch up over `/sync`. `cursor_too_old`: this session missed
// deliveries — an instance's NOTIFY listener reconnected and Postgres queues nothing
// for a disconnected listener, so the instance cannot say how many.
// `membership_changed` has no producer yet — no mutation of an EXISTING conversation's
// membership (add, remove, promote-to-group) is written on `main` today; conversation
// creation's own membership insert already goes through `metadataBump`
// (`internal/store/metadata.go`), and CANT-91's guard forces the first such mutation
// through the same helper, which becomes `membership_changed`'s owner.
// `retention_purge` has no producer yet; see CANT-67. Promoted from an inline enum by
// CANT-74 so that every client-open enum is a named type in all three languages.
type ResyncReason string

const (
	ResyncReasonCursorTooOld      ResyncReason = "cursor_too_old"
	ResyncReasonMembershipChanged ResyncReason = "membership_changed"
	ResyncReasonRetentionPurge    ResyncReason = "retention_purge"
)

// Valid reports whether v is a value this schema version defines.
func (v ResyncReason) Valid() bool {
	switch v {
	case ResyncReasonCursorTooOld, ResyncReasonMembershipChanged, ResyncReasonRetentionPurge:
		return true
	}
	return false
}

// checkResyncReason rejects a value this schema version does not define.
func checkResyncReason(v ResyncReason, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "cursor_too_old|membership_changed|retention_purge", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v ResyncReason) IsUnknown() bool { return v == "unknown" }

// clientResyncReason is checkResyncReason on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientResyncReason(v ResyncReason) ResyncReason {
	if v.Valid() {
		return v
	}
	reportUnknown("ResyncReason", string(v))
	return "unknown"
}

// What kind of install a device is, as it reported itself: `web`, `android` or
// `desktop`. Display-only; nothing authorizes on it. THIS ENUM IS CLIENT-OPEN
// (`x-catenary-client-open: true`, computed by the generator because it is reachable
// only from the server-emitted `Device`): a client that does not know a value decodes
// it to the `unknown` sentinel and renders it as a dash, and `x-wire-version` stays 1
// (CANT-74). `DevicePatchRequest.kind` is deliberately not this enum but a plain
// string with the same pattern, because an enum reachable from both a server-emitted
// and a client-authored type fails the build.
type DeviceKind string

const (
	DeviceKindWeb     DeviceKind = "web"
	DeviceKindAndroid DeviceKind = "android"
	DeviceKindDesktop DeviceKind = "desktop"
)

// Valid reports whether v is a value this schema version defines.
func (v DeviceKind) Valid() bool {
	switch v {
	case DeviceKindWeb, DeviceKindAndroid, DeviceKindDesktop:
		return true
	}
	return false
}

// checkDeviceKind rejects a value this schema version does not define.
func checkDeviceKind(v DeviceKind, p string) error {
	if !v.Valid() {
		return badf(p, "expected one of %s, got %q", "web|android|desktop", string(v))
	}
	return nil
}

// IsUnknown reports whether v is the sentinel a client-side decode writes for
// a value this schema version does not define (CANT-177). Valid is false for it.
func (v DeviceKind) IsUnknown() bool { return v == "unknown" }

// clientDeviceKind is checkDeviceKind on the client side: a value this schema
// version does not define is reported once and becomes the sentinel.
func clientDeviceKind(v DeviceKind) DeviceKind {
	if v.Valid() {
		return v
	}
	reportUnknown("DeviceKind", string(v))
	return "unknown"
}

// Tagged union on `kind`. Decoders MUST ignore an attachment whose `kind` they do not
// know rather than failing the whole message — a client that hard-errors on an unknown
// attachment type cannot be shipped ahead of a server that adds one.
type Attachment interface {
	isAttachment()
	// WireTag returns the discriminator value this member carries.
	WireTag() string
}

// AttachmentList is a JSON array of Attachment. It exists because encoding/json
// cannot unmarshal into a slice of interfaces: there is no concrete type to
// allocate. Unmarshalling SKIPS an element whose tag is unrecognised rather
// than failing, so a client or server built against an older schema loses the
// element and not the whole message.
type AttachmentList []Attachment

func (l *AttachmentList) UnmarshalJSON(b []byte) error {
	return l.decode(b, "AttachmentList", sideServer)
}

// decode is UnmarshalJSON with the caller's JSON path and decode side.
func (l *AttachmentList) decode(b []byte, p string, side decodeSide) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return decodeErr(p, err)
	}
	out := make(AttachmentList, 0, len(raw))
	for i, r := range raw {
		v, err := decodeAttachment(r, fmt.Sprintf("%s[%d]", p, i), side)
		if err != nil {
			return err // already carries its element path
		}
		if v == nil {
			continue
		}
		out = append(out, v)
	}
	*l = out
	return nil
}

// Anything a client may send over the socket. One JSON object per WebSocket text
// frame; never batched, never binary.
type ClientFrame interface {
	isClientFrame()
	// WireTag returns the discriminator value this member carries.
	WireTag() string
}

// ClientFrameList is a JSON array of ClientFrame. It exists because encoding/json
// cannot unmarshal into a slice of interfaces: there is no concrete type to
// allocate. Unmarshalling SKIPS an element whose tag is unrecognised rather
// than failing, so a client or server built against an older schema loses the
// element and not the whole message.
type ClientFrameList []ClientFrame

func (l *ClientFrameList) UnmarshalJSON(b []byte) error {
	return l.decode(b, "ClientFrameList", sideServer)
}

// decode is UnmarshalJSON with the caller's JSON path and decode side.
func (l *ClientFrameList) decode(b []byte, p string, side decodeSide) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return decodeErr(p, err)
	}
	out := make(ClientFrameList, 0, len(raw))
	for i, r := range raw {
		v, err := decodeClientFrame(r, fmt.Sprintf("%s[%d]", p, i), side)
		if err != nil {
			return err // already carries its element path
		}
		if v == nil {
			continue
		}
		out = append(out, v)
	}
	*l = out
	return nil
}

// Anything the server may send over the socket. ORDERING, AND IT IS NORMATIVE: every
// `message` frame that is the FIRST delivery of a message to this session arrives in
// ascending `log_seq`. AN INTRODUCTION SITS OUTSIDE THIS GUARANTEE: a `conversation`
// or `user` frame (CANT-113) carries no `log_seq` of its own, so ascending order is
// not defined between introductions, but each still arrives in the run of frames
// immediately preceding, on the same session, the `message` frame whose first delivery
// it introduces. A `message` frame for an id the client already holds is a re-emission
// — a changed `read_by` (CANT-92) — and the later record is authoritative. THE DEDUPE
// KEY IS THE MESSAGE ID, NEVER `log_seq`: a re-emission carries the message's original
// `log_seq`, so a client that discarded frames at or below a `log_seq` it had seen
// would discard the refresh. No frame in this union moves the client's cursor (CANT-24
// ruling 5).
type ServerFrame interface {
	isServerFrame()
	// WireTag returns the discriminator value this member carries.
	WireTag() string
}

// ServerFrameList is a JSON array of ServerFrame. It exists because encoding/json
// cannot unmarshal into a slice of interfaces: there is no concrete type to
// allocate. Unmarshalling SKIPS an element whose tag is unrecognised rather
// than failing, so a client or server built against an older schema loses the
// element and not the whole message.
type ServerFrameList []ServerFrame

func (l *ServerFrameList) UnmarshalJSON(b []byte) error {
	return l.decode(b, "ServerFrameList", sideServer)
}

// decode is UnmarshalJSON with the caller's JSON path and decode side.
func (l *ServerFrameList) decode(b []byte, p string, side decodeSide) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return decodeErr(p, err)
	}
	out := make(ServerFrameList, 0, len(raw))
	for i, r := range raw {
		v, err := decodeServerFrame(r, fmt.Sprintf("%s[%d]", p, i), side)
		if err != nil {
			return err // already carries its element path
		}
		if v == nil {
			continue
		}
		out = append(out, v)
	}
	*l = out
	return nil
}

type User struct {
	ID Uuid `json:"id"`
	// Display name. The typing-indicator naming rule uses the first whitespace-separated
	// token of this as the first name.
	Name string `json:"name"`
	// Two letters for the avatar tile. Server-derived so web and Flutter cannot disagree
	// about how to abbreviate a name — deriving this client-side is a two-implementation
	// problem for zero benefit.
	Initials *string   `json:"initials,omitempty"`
	Kind     *UserKind `json:"kind,omitempty"`
	// Present and TRUE when this account has been deactivated, and ABSENT otherwise —
	// never `false`. Emitted only when true, so every client and every conformance vector
	// written before this field existed is untouched: a server with nothing to say says
	// nothing, which is the same rule `absent and null mean the same thing` states from
	// the other side.
	//
	// A deactivated person cannot read, send or connect. Their membership rows STAY where
	// they were (CANT-33 ruling 7), so their old messages keep their author and a
	// reactivation finds their rooms as they left them — which is why a client needs
	// telling: this is what lets it grey the author of an old message, or say that the
	// other half of a direct conversation cannot read what is being typed at them.
	//
	// IT DOES NOT MAKE THE HEADER HONEST, AND IS NOT WHAT KEEPS `read_by` HONEST EITHER.
	// `Conversation.member_count` and `Message.read_by` do that by not counting a
	// deactivated member at all, on the server, where there is something to subtract from
	// — there is no member list on the wire, so a flag on `User` has nothing a client
	// could subtract it from.
	//
	// THE MOMENT IS DELIBERATELY NOT HERE. When somebody was deprovisioned is an
	// operator's question, and a timestamp on this type would answer it for every member
	// of every room they were in. A boolean rather than a status enum, because there are
	// two states and `User.kind` (CANT-76) is the enum-shaped question. CANT-135 ruling 2.
	Deactivated *bool `json:"deactivated,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a User: required fields must be
// present, and every constrained value is checked against the schema.
func (v *User) UnmarshalJSON(b []byte) error {
	return v.decode(b, "User", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *User) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID          *Uuid     `json:"id"`
		Name        *string   `json:"name"`
		Initials    *string   `json:"initials"`
		Kind        *UserKind `json:"kind"`
		Deactivated *bool     `json:"deactivated"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out User
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.Name == nil {
		return badf(p+".name", "required field is missing")
	}
	out.Name = *s.Name
	if s.Initials != nil {
		out.Initials = s.Initials
	}
	if s.Kind != nil {
		out.Kind = s.Kind
	}
	if s.Deactivated != nil {
		out.Deactivated = s.Deactivated
	}
	if err := checkUuid(out.ID, p+".id"); err != nil {
		return err
	}
	if utf8.RuneCountInString(out.Name) < 1 {
		return badf(p+".name", "name must be at least 1 characters, got %d", utf8.RuneCountInString(out.Name))
	}
	if out.Initials != nil {
		if utf8.RuneCountInString(*out.Initials) < 1 {
			return badf(p+".initials", "initials must be at least 1 characters, got %d", utf8.RuneCountInString(*out.Initials))
		}
		if utf8.RuneCountInString(*out.Initials) > 2 {
			return badf(p+".initials", "initials must be at most 2 characters, got %d", utf8.RuneCountInString(*out.Initials))
		}
	}
	if out.Kind != nil {
		if side == sideClient {
			*out.Kind = clientUserKind(*out.Kind)
		} else if err := checkUserKind(*out.Kind, p+".kind"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// One timed span of transcript, used by search's JUMP TO and by playback highlighting.
type TranscriptSegment struct {
	// Offset from the start of the clip.
	AtMs DurationMs `json:"at_ms"`
	Text string     `json:"text"`
}

// UnmarshalJSON decodes and VALIDATES a TranscriptSegment: required fields must be
// present, and every constrained value is checked against the schema.
func (v *TranscriptSegment) UnmarshalJSON(b []byte) error {
	return v.decode(b, "TranscriptSegment", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *TranscriptSegment) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		AtMs *DurationMs `json:"at_ms"`
		Text *string     `json:"text"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out TranscriptSegment
	if s.AtMs == nil {
		return badf(p+".at_ms", "required field is missing")
	}
	out.AtMs = *s.AtMs
	if s.Text == nil {
		return badf(p+".text", "required field is missing")
	}
	out.Text = *s.Text
	if err := checkDurationMs(out.AtMs, p+".at_ms"); err != nil {
		return err
	}
	*v = out
	return nil
}

type Transcript struct {
	State TranscriptState `json:"state"`
	// Present when state is `ready`.
	Text *string `json:"text,omitempty"`
	// Server-computed. The web client currently derives this from the text on screen so
	// the count cannot lie; that stays true — a client SHOULD prefer its own count of the
	// text it is actually rendering and treat this as a hint for collapsed state.
	WordCount *int64              `json:"word_count,omitempty"`
	Segments  []TranscriptSegment `json:"segments,omitempty"`
	// e.g. `whisper.cpp/small.en`. Recorded because a transcript's quality is not
	// interpretable without knowing what produced it, and R3 expects the model to be a
	// tunable knob.
	Engine *string `json:"engine,omitempty"`
	// BCP 47.
	Language *string `json:"language,omitempty"`
	// Server's own estimate of remaining work, shown while `pending`. A client must not
	// invent one.
	ETASec *int64 `json:"eta_sec,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a Transcript: required fields must be
// present, and every constrained value is checked against the schema.
func (v *Transcript) UnmarshalJSON(b []byte) error {
	return v.decode(b, "Transcript", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *Transcript) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		State     *TranscriptState   `json:"state"`
		Text      *string            `json:"text"`
		WordCount *int64             `json:"word_count"`
		Segments  *[]json.RawMessage `json:"segments"`
		Engine    *string            `json:"engine"`
		Language  *string            `json:"language"`
		ETASec    *int64             `json:"eta_sec"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out Transcript
	if s.State == nil {
		return badf(p+".state", "required field is missing")
	}
	out.State = *s.State
	if s.Text != nil {
		out.Text = s.Text
	}
	if s.WordCount != nil {
		out.WordCount = s.WordCount
	}
	if s.Segments != nil {
		out.Segments = make([]TranscriptSegment, len(*s.Segments))
		for i, raw := range *s.Segments {
			if err := out.Segments[i].decode(raw, fmt.Sprintf("%s[%d]", p+".segments", i), side); err != nil {
				return err
			}
		}
	}
	if s.Engine != nil {
		out.Engine = s.Engine
	}
	if s.Language != nil {
		out.Language = s.Language
	}
	if s.ETASec != nil {
		out.ETASec = s.ETASec
	}
	if side == sideClient {
		out.State = clientTranscriptState(out.State)
	} else if err := checkTranscriptState(out.State, p+".state"); err != nil {
		return err
	}
	if out.WordCount != nil {
		if *out.WordCount < 0 {
			return badf(p+".word_count", "word_count must be >= 0, got %v", *out.WordCount)
		}
	}
	if out.ETASec != nil {
		if *out.ETASec < 0 {
			return badf(p+".eta_sec", "eta_sec must be >= 0, got %v", *out.ETASec)
		}
	}
	*v = out
	return nil
}

type VoiceAttachment struct {
	// Media URL; stable, not time-limited. This server serves it relative to its own
	// origin under `/media/`. A client may rely on that path prefix only: it may replace
	// `/media/` with `/device-media/` to fetch the same bytes with its access token, and
	// may append `&v=thumb` to an image URL. Everything after the prefix is opaque.
	URL        string     `json:"url"`
	DurationMs DurationMs `json:"duration_ms"`
	// Amplitude peaks 0–100, computed server-side ONCE and stored with the message.
	// Deliberate call 13 of the design canvas: the bar pattern must be identical in web
	// and Flutter, which is only true if both render the same stored array.
	//
	// This is not a style preference. The canvas's own seeded generator multiplies by
	// 1103515245, which for seeds near 2^31 exceeds 2^53 — so JavaScript rounds where
	// Dart's 64-bit int does not, and the identical seed yields different bars. Any
	// client-side generation reintroduces that. Clients render this array and never
	// synthesise one.
	Peaks      []int64    `json:"peaks"`
	Transcript Transcript `json:"transcript"`
}

// UnmarshalJSON decodes and VALIDATES a VoiceAttachment: required fields must be
// present, and every constrained value is checked against the schema.
func (v *VoiceAttachment) UnmarshalJSON(b []byte) error {
	return v.decode(b, "VoiceAttachment", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *VoiceAttachment) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		URL        *string          `json:"url"`
		DurationMs *DurationMs      `json:"duration_ms"`
		Peaks      *[]int64         `json:"peaks"`
		Transcript *json.RawMessage `json:"transcript"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out VoiceAttachment
	if s.URL == nil {
		return badf(p+".url", "required field is missing")
	}
	out.URL = *s.URL
	if s.DurationMs == nil {
		return badf(p+".duration_ms", "required field is missing")
	}
	out.DurationMs = *s.DurationMs
	if s.Peaks == nil {
		return badf(p+".peaks", "required field is missing")
	}
	out.Peaks = *s.Peaks
	if s.Transcript == nil {
		return badf(p+".transcript", "required field is missing")
	}
	if err := out.Transcript.decode(*s.Transcript, p+".transcript", side); err != nil {
		return err
	}
	if err := checkDurationMs(out.DurationMs, p+".duration_ms"); err != nil {
		return err
	}
	if len(out.Peaks) > 512 {
		return badf(p+".peaks", "must have at most 512 items, got %d", len(out.Peaks))
	}
	for i0, v0 := range out.Peaks {
		_ = i0
		if v0 < 0 {
			return badf(fmt.Sprintf("%s[%d]", p+".peaks", i0), "peaks must be >= 0, got %v", v0)
		}
		if v0 > 100 {
			return badf(fmt.Sprintf("%s[%d]", p+".peaks", i0), "peaks must be <= 100, got %v", v0)
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "voice".
func (VoiceAttachment) WireTag() string { return "voice" }

// MarshalJSON injects the constant "kind" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v VoiceAttachment) MarshalJSON() ([]byte, error) {
	type alias VoiceAttachment
	return json.Marshal(struct {
		T string `json:"kind"`
		alias
	}{T: "voice", alias: alias(v)})
}

func (VoiceAttachment) isAttachment() {}

type ImageAttachment struct {
	// Media URL; stable, not time-limited. This server serves it relative to its own
	// origin under `/media/`. A client may rely on that path prefix only: it may replace
	// `/media/` with `/device-media/` to fetch the same bytes with its access token, and
	// may append `&v=thumb` to an image URL. Everything after the prefix is opaque.
	URL      string `json:"url"`
	Filename string `json:"filename"`
	// Stored intrinsic width. The client caps the rendered box at 340x400 from this ratio,
	// so the row height is final before a byte of image data arrives — which is the
	// property the blurhash placeholder exists to protect.
	Width  int64 `json:"width"`
	Height int64 `json:"height"`
	Bytes  int64 `json:"bytes"`
	// Blurhash. Absent means render the plane flat; never means block on the image.
	Placeholder *string `json:"placeholder,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a ImageAttachment: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ImageAttachment) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ImageAttachment", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ImageAttachment) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		URL         *string `json:"url"`
		Filename    *string `json:"filename"`
		Width       *int64  `json:"width"`
		Height      *int64  `json:"height"`
		Bytes       *int64  `json:"bytes"`
		Placeholder *string `json:"placeholder"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ImageAttachment
	if s.URL == nil {
		return badf(p+".url", "required field is missing")
	}
	out.URL = *s.URL
	if s.Filename == nil {
		return badf(p+".filename", "required field is missing")
	}
	out.Filename = *s.Filename
	if s.Width == nil {
		return badf(p+".width", "required field is missing")
	}
	out.Width = *s.Width
	if s.Height == nil {
		return badf(p+".height", "required field is missing")
	}
	out.Height = *s.Height
	if s.Bytes == nil {
		return badf(p+".bytes", "required field is missing")
	}
	out.Bytes = *s.Bytes
	if s.Placeholder != nil {
		out.Placeholder = s.Placeholder
	}
	if out.Width < 1 {
		return badf(p+".width", "width must be >= 1, got %v", out.Width)
	}
	if out.Height < 1 {
		return badf(p+".height", "height must be >= 1, got %v", out.Height)
	}
	if out.Bytes < 0 {
		return badf(p+".bytes", "bytes must be >= 0, got %v", out.Bytes)
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "image".
func (ImageAttachment) WireTag() string { return "image" }

// MarshalJSON injects the constant "kind" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ImageAttachment) MarshalJSON() ([]byte, error) {
	type alias ImageAttachment
	return json.Marshal(struct {
		T string `json:"kind"`
		alias
	}{T: "image", alias: alias(v)})
}

func (ImageAttachment) isAttachment() {}

// A link preview card (CANT-308): what the server's own fetch of url saw when the
// sender composed the message, frozen into the message. It is a SNAPSHOT: the page may
// have changed or vanished since, no client refetches it and no client ever contacts
// the target. title, description and site_name are text the TARGET PAGE chose,
// length-capped and stripped of control characters by the server; clients render them
// as plain text, never as markup. The host a client shows is derived from url, never
// from site_name; final_host, when present, is shown after it as where the page was
// actually served from. image_url is a stable signed media URL like
// ImageAttachment.url, with the same &v=thumb variant; image_width and image_height
// are present together or not at all. Decoders that do not know this kind drop the
// attachment and keep the message.
type LinkAttachment struct {
	// The URL as the sender typed it, http or https. Its host is what a client shows;
	// nothing else on the card vouches for it.
	URL string `json:"url"`
	// The page's own title (og:title, twitter:title or <title>), at most 200 characters.
	// Page-chosen text: render as plain text.
	Title *string `json:"title,omitempty"`
	// The page's own description, at most 300 characters. Page-chosen text: render as
	// plain text.
	Description *string `json:"description,omitempty"`
	// Deprecated (CANT-331): no longer set by the server; cards made before CANT-331 may
	// carry the page's og:site_name. Never the host a client shows: derive that from url.
	SiteName *string `json:"site_name,omitempty"`
	// A stable signed media URL for the card image, with the same form and client rules as
	// ImageAttachment.url. Absent for a text-only card.
	ImageURL *string `json:"image_url,omitempty"`
	// Stored intrinsic width of the card image. Present together with image_height, or not
	// at all.
	ImageWidth *int64 `json:"image_width,omitempty"`
	// Stored intrinsic height of the card image. Present together with image_width, or not
	// at all.
	ImageHeight *int64 `json:"image_height,omitempty"`
	// Blurhash. Absent means render the plane flat; never means block on the image.
	ImagePlaceholder *string `json:"image_placeholder,omitempty"`
	// The host the server's fetch finally got the page from, when a redirect took it off
	// the site of url (CANT-331): lowercase ASCII, an IDN as punycode (xn--), an IPv6
	// literal in brackets, no scheme, port, path or query. Absent when nothing redirected,
	// when every hop stayed on url's site (judged by the server against the public suffix
	// list when the card was made, so a www. or go. hop leaves it absent), and on every
	// card made before this field existed. Absent means show url's host alone. A client
	// shows it only as a second host after url's own, normalized the same way, and never
	// instead of it: url is what a tap opens. The target's redirects chose it, so it is
	// bounded to a host by this pattern and is never rendered as a link.
	FinalHost *string `json:"final_host,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a LinkAttachment: required fields must be
// present, and every constrained value is checked against the schema.
func (v *LinkAttachment) UnmarshalJSON(b []byte) error {
	return v.decode(b, "LinkAttachment", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *LinkAttachment) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		URL              *string `json:"url"`
		Title            *string `json:"title"`
		Description      *string `json:"description"`
		SiteName         *string `json:"site_name"`
		ImageURL         *string `json:"image_url"`
		ImageWidth       *int64  `json:"image_width"`
		ImageHeight      *int64  `json:"image_height"`
		ImagePlaceholder *string `json:"image_placeholder"`
		FinalHost        *string `json:"final_host"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out LinkAttachment
	if s.URL == nil {
		return badf(p+".url", "required field is missing")
	}
	out.URL = *s.URL
	if s.Title != nil {
		out.Title = s.Title
	}
	if s.Description != nil {
		out.Description = s.Description
	}
	if s.SiteName != nil {
		out.SiteName = s.SiteName
	}
	if s.ImageURL != nil {
		out.ImageURL = s.ImageURL
	}
	if s.ImageWidth != nil {
		out.ImageWidth = s.ImageWidth
	}
	if s.ImageHeight != nil {
		out.ImageHeight = s.ImageHeight
	}
	if s.ImagePlaceholder != nil {
		out.ImagePlaceholder = s.ImagePlaceholder
	}
	if s.FinalHost != nil {
		out.FinalHost = s.FinalHost
	}
	if out.ImageWidth != nil {
		if *out.ImageWidth < 1 {
			return badf(p+".image_width", "image_width must be >= 1, got %v", *out.ImageWidth)
		}
	}
	if out.ImageHeight != nil {
		if *out.ImageHeight < 1 {
			return badf(p+".image_height", "image_height must be >= 1, got %v", *out.ImageHeight)
		}
	}
	if out.FinalHost != nil {
		if !regexp.MustCompile(`^(?:(?:[a-z0-9_-]{1,63}\.)+[a-z0-9_-]{1,63}|\[[0-9a-f:.]+\])$`).MatchString(*out.FinalHost) {
			return badf(p+".final_host", "final_host must match %s, got %q", `^(?:(?:[a-z0-9_-]{1,63}\.)+[a-z0-9_-]{1,63}|\[[0-9a-f:.]+\])$`, *out.FinalHost)
		}
		if utf8.RuneCountInString(*out.FinalHost) > 253 {
			return badf(p+".final_host", "final_host must be at most 253 characters, got %d", utf8.RuneCountInString(*out.FinalHost))
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "link".
func (LinkAttachment) WireTag() string { return "link" }

// MarshalJSON injects the constant "kind" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v LinkAttachment) MarshalJSON() ([]byte, error) {
	type alias LinkAttachment
	return json.Marshal(struct {
		T string `json:"kind"`
		alias
	}{T: "link", alias: alias(v)})
}

func (LinkAttachment) isAttachment() {}

type ReplyRef struct {
	MessageID Uuid         `json:"message_id"`
	AuthorID  Uuid         `json:"author_id"`
	Kind      ReplyRefKind `json:"kind"`
	// One line, rendered from the LIVE source message server-side, not frozen at send
	// time. That is what lets a reply to a voice note back-fill its preview when the
	// transcript lands. IT MAY BE THE EMPTY STRING: a voice source with no text of its own
	// and no transcript text (its transcript is pending, failed, or finished with no
	// words) previews as empty, and empty does not say which. A client draws its own label
	// for an empty voice preview, one that claims nothing it cannot back, and never an
	// empty line. FRESHNESS: a held empty preview is not refreshed by a catch-up, which
	// never re-serves a held message. A client that has the source message loaded reads
	// the transcript state from it; one that does not keeps the empty preview until a
	// bootstrap serves the reply again.
	Preview    string      `json:"preview"`
	DurationMs *DurationMs `json:"duration_ms,omitempty"`
	URL        *string     `json:"url,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a ReplyRef: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ReplyRef) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ReplyRef", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ReplyRef) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		MessageID  *Uuid         `json:"message_id"`
		AuthorID   *Uuid         `json:"author_id"`
		Kind       *ReplyRefKind `json:"kind"`
		Preview    *string       `json:"preview"`
		DurationMs *DurationMs   `json:"duration_ms"`
		URL        *string       `json:"url"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ReplyRef
	if s.MessageID == nil {
		return badf(p+".message_id", "required field is missing")
	}
	out.MessageID = *s.MessageID
	if s.AuthorID == nil {
		return badf(p+".author_id", "required field is missing")
	}
	out.AuthorID = *s.AuthorID
	if s.Kind == nil {
		return badf(p+".kind", "required field is missing")
	}
	out.Kind = *s.Kind
	if s.Preview == nil {
		return badf(p+".preview", "required field is missing")
	}
	out.Preview = *s.Preview
	if s.DurationMs != nil {
		out.DurationMs = s.DurationMs
	}
	if s.URL != nil {
		out.URL = s.URL
	}
	if err := checkUuid(out.MessageID, p+".message_id"); err != nil {
		return err
	}
	if err := checkUuid(out.AuthorID, p+".author_id"); err != nil {
		return err
	}
	if side == sideClient {
		out.Kind = clientReplyRefKind(out.Kind)
	} else if err := checkReplyRefKind(out.Kind, p+".kind"); err != nil {
		return err
	}
	if out.DurationMs != nil {
		if err := checkDurationMs(*out.DurationMs, p+".duration_ms"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

type Message struct {
	ID  Uuid `json:"id"`
	Seq Seq  `json:"seq"`
	// Where the message sits in the server-global log. Not a dedupe key — that is `id` —
	// and not a cursor a client moves on receipt; see `ServerFrame` and `SyncResponse`
	// (CANT-24).
	LogSeq         LogSeq         `json:"log_seq"`
	ConversationID Uuid           `json:"conversation_id"`
	AuthorID       Uuid           `json:"author_id"`
	At             Timestamp      `json:"at"`
	Text           *string        `json:"text,omitempty"`
	Attachments    AttachmentList `json:"attachments,omitempty"`
	ReplyTo        *ReplyRef      `json:"reply_to,omitempty"`
	State          DeliveryState  `json:"state"`
	// How many members have read it, out of `Conversation.member_count`: rooms render that
	// fraction as READ 5/7. THE AUTHOR COUNTS, and counts from the moment the message
	// exists — you have read what you wrote. Both halves of the fraction have to count the
	// same population or the numerator can never reach the denominator: an earlier draft
	// of this counted members other than the author while member_count counted everybody,
	// so a room where every single member had read a message still reported READ 6/7,
	// permanently, and the canvas's own READ 7/7 was unreachable. The author's half is a
	// DERIVATION rather than a stored receipt, because sending does not advance the
	// sender's read_seq — that was built and removed for swallowing their own unread
	// backlog. BOTH HALVES COUNT ACTIVE MEMBERS: a member counts iff their account is not
	// deactivated, and `member_count` and `read_by` apply that one test in the same serve,
	// so a member who is deactivated stops counting in both exactly as one who left does,
	// and a reactivated one counts again — with the receipt they already had, so the
	// numerator returns to where it was. One who joined afterwards is in the denominator
	// before their own receipt puts them in the numerator. That is what keeps n/n
	// reachable across a join, a departure or an offboard.
	//
	// AND IT HOLDS PER SERVE, WHICH IS NOT THE SAME AS ACROSS TWO OF THEM: A HELD
	// `read_by` MAY BE STALE AGAINST A FRESHER `member_count`. Both halves are computed
	// together in the serve that carries them, so a page is always internally consistent.
	// But the two live on two records with two freshnesses: `member_count` rides every
	// page that carries the conversation, while a message is on a `/sync` page only when
	// its `log_seq` is above the caller's cursor, and neither an offboard nor its reversal
	// moves a message's `log_seq` — deliberately, because `seq` is dense. So after a
	// deactivation a client can hold `read_by: 7` beside a fresh `member_count: 6`. THE
	// RENDER RULE, STATED ONCE HERE AND IMPLEMENTED ONCE PER CLIENT (CANT-140 ruling 2): a
	// client renders `min(read_by, member_count)` over `member_count`, with `read_by` from
	// the message as last served and `member_count` from the conversation as last served.
	// The fraction never exceeds one, `READ 7/6` is unrenderable, and a numerator that is
	// stale reads as at most the room. What the clamp cannot do is correct a stale
	// numerator, in either direction: a message every active member has read can render
	// one short (the reversal restored a reader the held count never had), and a message
	// some members had read can render one HIGH (the held count still includes the
	// deactivated reader, and the clamp only bites when the count exceeds the room — `5/6`
	// against a truth of `4/6`), until it is refreshed. How a held `read_by` IS refreshed
	// is `DeliveryState`'s FRESHNESS paragraph — a receipt, a deactivation or a
	// reactivation re-emits the message to its author over the socket, a catch-up never
	// re-serves it, a bootstrap serves it fresh. This is a rendering rule of the same
	// shape as the "N NEW" rule: one sentence in the schema, one line in each client, and
	// no client derives a count of its own.
	//
	// `0` therefore does NOT mean "nobody else has read it" — with the author counted by
	// identity that is unreachable — and it has THREE causes: the author has left the
	// conversation, or the author is DEACTIVATED, and in either case no active member's
	// receipt has passed the message. CANT-135 ruling 1 re-scoped BOTH halves together,
	// because re-scoping one of them is the READ 6/7 bug the paragraph above is about,
	// arriving from the other side.
	ReadBy *int64 `json:"read_by,omitempty"`
	// Echoed back to the sender only, so a client can match a broadcast message against
	// its own outbox entry when the `ack` and the `message` frame race. Other members
	// never receive it.
	ClientID *Uuid      `json:"client_id,omitempty"`
	EditedAt *Timestamp `json:"edited_at,omitempty"`
	// A tombstone. The row keeps its seq — deleting a message must not renumber the
	// conversation, or every other client's unread arithmetic breaks.
	Deleted *bool `json:"deleted,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a Message: required fields must be
// present, and every constrained value is checked against the schema.
func (v *Message) UnmarshalJSON(b []byte) error {
	return v.decode(b, "Message", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *Message) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID             *Uuid            `json:"id"`
		Seq            *Seq             `json:"seq"`
		LogSeq         *LogSeq          `json:"log_seq"`
		ConversationID *Uuid            `json:"conversation_id"`
		AuthorID       *Uuid            `json:"author_id"`
		At             *Timestamp       `json:"at"`
		Text           *string          `json:"text"`
		Attachments    *json.RawMessage `json:"attachments"`
		ReplyTo        *json.RawMessage `json:"reply_to"`
		State          *DeliveryState   `json:"state"`
		ReadBy         *int64           `json:"read_by"`
		ClientID       *Uuid            `json:"client_id"`
		EditedAt       *Timestamp       `json:"edited_at"`
		Deleted        *bool            `json:"deleted"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out Message
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.Seq == nil {
		return badf(p+".seq", "required field is missing")
	}
	out.Seq = *s.Seq
	if s.LogSeq == nil {
		return badf(p+".log_seq", "required field is missing")
	}
	out.LogSeq = *s.LogSeq
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.AuthorID == nil {
		return badf(p+".author_id", "required field is missing")
	}
	out.AuthorID = *s.AuthorID
	if s.At == nil {
		return badf(p+".at", "required field is missing")
	}
	out.At = *s.At
	if s.Text != nil {
		out.Text = s.Text
	}
	if s.Attachments != nil {
		if err := out.Attachments.decode(*s.Attachments, p+".attachments", side); err != nil {
			return err
		}
	}
	if s.ReplyTo != nil {
		out.ReplyTo = new(ReplyRef)
		if err := out.ReplyTo.decode(*s.ReplyTo, p+".reply_to", side); err != nil {
			return err
		}
	}
	if s.State == nil {
		return badf(p+".state", "required field is missing")
	}
	out.State = *s.State
	if s.ReadBy != nil {
		out.ReadBy = s.ReadBy
	}
	if s.ClientID != nil {
		out.ClientID = s.ClientID
	}
	if s.EditedAt != nil {
		out.EditedAt = s.EditedAt
	}
	if s.Deleted != nil {
		out.Deleted = s.Deleted
	}
	if err := checkUuid(out.ID, p+".id"); err != nil {
		return err
	}
	if err := checkSeq(out.Seq, p+".seq"); err != nil {
		return err
	}
	if err := checkLogSeq(out.LogSeq, p+".log_seq"); err != nil {
		return err
	}
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	if err := checkUuid(out.AuthorID, p+".author_id"); err != nil {
		return err
	}
	if err := checkTimestamp(out.At, p+".at"); err != nil {
		return err
	}
	if side == sideClient {
		out.State = clientDeliveryState(out.State)
	} else if err := checkDeliveryState(out.State, p+".state"); err != nil {
		return err
	}
	if out.ReadBy != nil {
		if *out.ReadBy < 0 {
			return badf(p+".read_by", "read_by must be >= 0, got %v", *out.ReadBy)
		}
	}
	if out.ClientID != nil {
		if err := checkUuid(*out.ClientID, p+".client_id"); err != nil {
			return err
		}
	}
	if out.EditedAt != nil {
		if err := checkTimestamp(*out.EditedAt, p+".edited_at"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

type Conversation struct {
	ID   Uuid             `json:"id"`
	Kind ConversationKind `json:"kind"`
	// REQUIRED. For kind: group, the room's own stored name. For kind: direct, the other
	// member's display name AS OF THE SERVE THAT CARRIED IT: a fallback for a client that
	// cannot yet resolve other_member_id, never the title once it can. A held Conversation
	// record is NOT re-emitted when the other member's display name changes (re-emission
	// triggers on head_seq, first_unread_seq and membership only) while the renamed User
	// record IS ('send the full record whenever … their name … changed'), so a client that
	// cached this string instead would show a name the server has already corrected
	// everywhere else; a full bootstrap serves this fresh regardless. For kind: self, the
	// stored name `Notes`, served as stored and the same for every reader because a self
	// conversation has exactly one.
	Name string `json:"name"`
	// OPTIONAL. Present iff kind is direct; absent for kind: group and for kind: self,
	// which has no other member. Names the other member of a direct conversation, resolved
	// the same way name is. An id with no matching User yet means NOT YET KNOWN, never NO
	// SUCH PERSON: on /sync and on a socket introduction this always rides the same page
	// or frame as the User it names; the one exception is POST /conversations/direct's
	// response, closed on the caller's own next /sync page. KIND IS MUTABLE — a third
	// member promotes a direct to a group — so a later record REPLACES this field rather
	// than merging with one already held. A CLIENT TITLES A DIRECT BY THE User THIS ID
	// NAMES, read fresh on every render, not by name (above).
	OtherMemberID *Uuid `json:"other_member_id,omitempty"`
	// How many people are in this room, as the server counts them at serve time: the
	// thread header renders it as the `7` in `7 MEMBERS`, and `Message.read_by` is the
	// numerator over it.
	//
	// IT IS THE DENOMINATOR AS OF THE PAGE THAT CARRIED IT, AND IT IS FRESHER THAN THE
	// NUMERATOR: this record rides every page on which the room's membership changed,
	// while a held message is never re-served by a catch-up. A client renders
	// `min(read_by, member_count)` over this value — the rule is stated once, on
	// `Message.read_by` — and never a numerator above it.
	//
	// BOTH HALVES COUNT ACTIVE MEMBERS: a member counts iff their account is not
	// deactivated, and `member_count` and `read_by` apply that one test in the same serve,
	// so a member who is deactivated stops counting in both exactly as one who left does,
	// and a reactivated one counts again. That is what keeps the fraction able to reach
	// n/n.
	//
	// BOTS COUNT — a bot is a member that can read, and `kind` is no part of the test. A
	// DEACTIVATED PERSON DOES NOT: they cannot read, send or connect, so counting them
	// would make this header claim somebody the server cannot deliver to, which is the one
	// thing a client must never assert. CANT-135 ruling 1 re-scoped it, as a clarification
	// rather than a breaking change — see the compatibility policy in this schema's own
	// description.
	//
	// NEVER BELOW 1, AND THE REASON IS DELIVERABILITY RATHER THAN ARITHMETIC. On `/sync`
	// the floor is the reader: a page is served only to a member who is active, so the
	// reader is always in their own count. The server also computes this number once per
	// member when it fans a message out, and that pass does not skip a deactivated member
	// — their `Conversation` would carry a smaller count, and in a room where every member
	// had been deprovisioned it would carry 0. No such record can reach anybody: a
	// deactivated account holds no live socket, because deactivating one severs every
	// session it has. So the constraint holds on what can be DELIVERED, which is a weaker
	// guarantee than the count itself and is stated that way here because a decoder
	// enforces the bound. For kind: self it is 1: the owner, counted by the same
	// active-member predicate as every other room. A client does not render it for a self
	// conversation.
	MemberCount int64 `json:"member_count"`
	Muted       *bool `json:"muted,omitempty"`
	// The first seq the reader had not seen when this record was served; absent means
	// nothing was unread THROUGH `head_seq`, and says nothing about a message above it. A
	// CLIENT RENDERS FROM THIS AND THE MESSAGES IT HOLDS: the first unread is this field
	// when present, and otherwise the first held message from somebody else with `seq >
	// head_seq`; the unread messages are the held messages from others at or above it,
	// less any the client has itself sent a receipt for. The rail's badge counts those,
	// and the thread's "N NEW" rule starts from the same derivation and may be held still
	// for the length of a visit. Before reporting `up_to_seq` a client holds every seq
	// from this field, or from `head_seq + 1` when it is absent, up to the one it reports.
	// FRESHNESS: the record is served again on every `/sync` page carrying a message of
	// the conversation, and after the reader's own receipt advances from any of their
	// devices; the live `conversation` frame that introduces a conversation at its first
	// message also replaces a held record, and a live `message` frame does not refresh it,
	// which is why the derivation above reads held messages. A bootstrap serves every
	// record fresh. A message delivered above `head_seq` that another of the reader's
	// devices has already read counts as unread until the record is served again. There is
	// deliberately NO stored unread count on the wire, because a count and a marker can
	// disagree: your own messages are never unread, so a count computed anywhere but from
	// this marker and the held messages gets it wrong.
	FirstUnreadSeq *Seq `json:"first_unread_seq,omitempty"`
	// Newest seq the server holds for this conversation, or 0 when it holds none yet.
	// INLINE RATHER THAN Seq (CANT-75): Seq's own minimum is 1 because a MESSAGE's ordinal
	// is never 0, and that stays true — but head_seq is not a message's ordinal, it is a
	// fact about the conversation, and a conversation CAN hold none. Find-or-create can
	// hand back a direct conversation the instant it exists, before either member has sent
	// anything into it, and 0 is the honest answer for what a resync would count towards
	// there: nothing yet. What a resync counts towards, and what the numeric resync
	// progress is a fraction of.
	HeadSeq int64 `json:"head_seq"`
	// Per-conversation override of the global infinite retention. Absent means keep
	// forever.
	RetentionDays *int64 `json:"retention_days,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a Conversation: required fields must be
// present, and every constrained value is checked against the schema.
func (v *Conversation) UnmarshalJSON(b []byte) error {
	return v.decode(b, "Conversation", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *Conversation) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID             *Uuid             `json:"id"`
		Kind           *ConversationKind `json:"kind"`
		Name           *string           `json:"name"`
		OtherMemberID  *Uuid             `json:"other_member_id"`
		MemberCount    *int64            `json:"member_count"`
		Muted          *bool             `json:"muted"`
		FirstUnreadSeq *Seq              `json:"first_unread_seq"`
		HeadSeq        *int64            `json:"head_seq"`
		RetentionDays  *int64            `json:"retention_days"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out Conversation
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.Kind == nil {
		return badf(p+".kind", "required field is missing")
	}
	out.Kind = *s.Kind
	if s.Name == nil {
		return badf(p+".name", "required field is missing")
	}
	out.Name = *s.Name
	if s.OtherMemberID != nil {
		out.OtherMemberID = s.OtherMemberID
	}
	if s.MemberCount == nil {
		return badf(p+".member_count", "required field is missing")
	}
	out.MemberCount = *s.MemberCount
	if s.Muted != nil {
		out.Muted = s.Muted
	}
	if s.FirstUnreadSeq != nil {
		out.FirstUnreadSeq = s.FirstUnreadSeq
	}
	if s.HeadSeq == nil {
		return badf(p+".head_seq", "required field is missing")
	}
	out.HeadSeq = *s.HeadSeq
	if s.RetentionDays != nil {
		out.RetentionDays = s.RetentionDays
	}
	if err := checkUuid(out.ID, p+".id"); err != nil {
		return err
	}
	if side == sideClient {
		out.Kind = clientConversationKind(out.Kind)
	} else if err := checkConversationKind(out.Kind, p+".kind"); err != nil {
		return err
	}
	if out.OtherMemberID != nil {
		if err := checkUuid(*out.OtherMemberID, p+".other_member_id"); err != nil {
			return err
		}
	}
	if out.MemberCount < 1 {
		return badf(p+".member_count", "member_count must be >= 1, got %v", out.MemberCount)
	}
	if out.FirstUnreadSeq != nil {
		if err := checkSeq(*out.FirstUnreadSeq, p+".first_unread_seq"); err != nil {
			return err
		}
	}
	if out.HeadSeq < 0 {
		return badf(p+".head_seq", "head_seq must be >= 0, got %v", out.HeadSeq)
	}
	if out.HeadSeq > 9007199254740991 {
		return badf(p+".head_seq", "head_seq must be <= 9007199254740991, got %v", out.HeadSeq)
	}
	if out.RetentionDays != nil {
		if *out.RetentionDays < 1 {
			return badf(p+".retention_days", "retention_days must be >= 1, got %v", *out.RetentionDays)
		}
	}
	*v = out
	return nil
}

// First frame the client sends after the socket opens. The server answers with `ready`
// or `error`. FRAMES SENT BEFORE `ready` IS RECEIVED ARE ACCEPTED AND ANSWERED — a
// `send` is acked, a `read` is applied; only the server's heartbeat clock waits for
// `ready`, because that is where the interval is announced. A client may issue its
// first `/sync` before the socket is up: in wire version 1 the socket does not resume,
// `/sync` does (CANT-24).
type ClientHello struct {
	// The version of THIS schema the client was generated from. The server refuses a
	// version it cannot speak with an `error` frame rather than failing halfway through a
	// session.
	WireVersion int64 `json:"wire_version"`
	// Stable per install. D2 makes the device the unit of credential and of revocation, so
	// it is the unit here too.
	DeviceID Uuid `json:"device_id"`
	// The client's cursor as it holds it — the `log_seq` of the last `/sync` page it fully
	// received, and nothing else moves it. THE SERVER STREAMS NOTHING IN WIRE VERSION 1
	// (CANT-24 ruling 0): it records this against head, which is the only measurement of
	// reconnect gaps the deployment has, and answers `ready{resumed: false}`. The client
	// catches up over `/sync` from this value whatever `ready` says. Absent means the
	// client holds no cursor and its `/sync` starts at 0. A client that sends a cursor
	// must be prepared for `resumed: false` as the ordinary case — it is not a failure.
	ResumeFromLogSeq *LogSeq `json:"resume_from_log_seq,omitempty"`
	// Free-form build identifier for logs, e.g. `catenary-web/0.3.1`. Never parsed.
	ClientInfo *string `json:"client_info,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a ClientHello: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ClientHello) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ClientHello", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ClientHello) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		WireVersion      *int64  `json:"wire_version"`
		DeviceID         *Uuid   `json:"device_id"`
		ResumeFromLogSeq *LogSeq `json:"resume_from_log_seq"`
		ClientInfo       *string `json:"client_info"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ClientHello
	if s.WireVersion == nil {
		return badf(p+".wire_version", "required field is missing")
	}
	out.WireVersion = *s.WireVersion
	if s.DeviceID == nil {
		return badf(p+".device_id", "required field is missing")
	}
	out.DeviceID = *s.DeviceID
	if s.ResumeFromLogSeq != nil {
		out.ResumeFromLogSeq = s.ResumeFromLogSeq
	}
	if s.ClientInfo != nil {
		out.ClientInfo = s.ClientInfo
	}
	if out.WireVersion < 1 {
		return badf(p+".wire_version", "wire_version must be >= 1, got %v", out.WireVersion)
	}
	if err := checkUuid(out.DeviceID, p+".device_id"); err != nil {
		return err
	}
	if out.ResumeFromLogSeq != nil {
		if err := checkLogSeq(*out.ResumeFromLogSeq, p+".resume_from_log_seq"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "hello".
func (ClientHello) WireTag() string { return "hello" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ClientHello) MarshalJSON() ([]byte, error) {
	type alias ClientHello
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "hello", alias: alias(v)})
}

func (ClientHello) isClientFrame() {}

type ServerReady struct {
	SessionID Uuid `json:"session_id"`
	// The version of THIS schema the server was generated from. Optional and additive
	// (CANT-74): a client that logs an unknown enum value can say how far apart the two
	// ends are instead of only that a value was unknown. Never a signal to change
	// behaviour — the compatibility policy is what the client already does.
	WireVersion *int64 `json:"wire_version,omitempty"`
	// Lets a client with a skewed clock render correct relative timestamps by offset
	// rather than trusting its own clock.
	ServerTime Timestamp `json:"server_time"`
	// How often the client must send `ping`. SERVER-DRIVEN ON PURPOSE (R1/IDEA-24): the
	// 30–45 s window sits under Cloudflare's ~100 s idle timeout, and if that constant
	// lived in two clients it would be two constants that drift, with the Flutter one
	// discovered wrong only in the field. Here the number is deployed, not shipped.
	HeartbeatIntervalSec int64 `json:"heartbeat_interval_sec"`
	// How many unanswered pings before the client severs deliberately and reconnects. R1
	// sets this at 2. Waiting for the OS to notice a half-open socket is the failure this
	// exists to prevent.
	MissedPongLimit int64 `json:"missed_pong_limit"`
	// The head this session attached at — what the client's `/sync` catch-up is counting
	// towards. A value BELOW the client's own cursor means the server's log is behind the
	// client's — a restore, or the wrong server — and the client discards messages,
	// conversations, users and the cursor, then bootstraps from 0 (CANT-24 client
	// obligation 4). Not a signal to stream: the client never decides that from this
	// number, and after `resumed: false` this value does not move the cursor.
	LogSeq LogSeq `json:"log_seq"`
	// True only when every visible message above the client's cursor preceded this frame
	// in ascending `log_seq`, so that `log_seq` is now the cursor to hold. THE SERVER DOES
	// NOT SET IT IN WIRE VERSION 1 (CANT-24 ruling 0): the socket does not resume, `/sync`
	// does, and a client that treats `true` as `false` is always correct. False means:
	// catch up over `/sync` from your cursor before trusting anything you render, and do
	// not move the cursor on socket frames — only a `/sync` page moves it (ruling 5).
	Resumed bool `json:"resumed"`
}

// UnmarshalJSON decodes and VALIDATES a ServerReady: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerReady) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerReady", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerReady) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		SessionID            *Uuid      `json:"session_id"`
		WireVersion          *int64     `json:"wire_version"`
		ServerTime           *Timestamp `json:"server_time"`
		HeartbeatIntervalSec *int64     `json:"heartbeat_interval_sec"`
		MissedPongLimit      *int64     `json:"missed_pong_limit"`
		LogSeq               *LogSeq    `json:"log_seq"`
		Resumed              *bool      `json:"resumed"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerReady
	if s.SessionID == nil {
		return badf(p+".session_id", "required field is missing")
	}
	out.SessionID = *s.SessionID
	if s.WireVersion != nil {
		out.WireVersion = s.WireVersion
	}
	if s.ServerTime == nil {
		return badf(p+".server_time", "required field is missing")
	}
	out.ServerTime = *s.ServerTime
	if s.HeartbeatIntervalSec == nil {
		return badf(p+".heartbeat_interval_sec", "required field is missing")
	}
	out.HeartbeatIntervalSec = *s.HeartbeatIntervalSec
	if s.MissedPongLimit == nil {
		return badf(p+".missed_pong_limit", "required field is missing")
	}
	out.MissedPongLimit = *s.MissedPongLimit
	if s.LogSeq == nil {
		return badf(p+".log_seq", "required field is missing")
	}
	out.LogSeq = *s.LogSeq
	if s.Resumed == nil {
		return badf(p+".resumed", "required field is missing")
	}
	out.Resumed = *s.Resumed
	if err := checkUuid(out.SessionID, p+".session_id"); err != nil {
		return err
	}
	if out.WireVersion != nil {
		if *out.WireVersion < 1 {
			return badf(p+".wire_version", "wire_version must be >= 1, got %v", *out.WireVersion)
		}
	}
	if err := checkTimestamp(out.ServerTime, p+".server_time"); err != nil {
		return err
	}
	if out.HeartbeatIntervalSec < 5 {
		return badf(p+".heartbeat_interval_sec", "heartbeat_interval_sec must be >= 5, got %v", out.HeartbeatIntervalSec)
	}
	if out.HeartbeatIntervalSec > 90 {
		return badf(p+".heartbeat_interval_sec", "heartbeat_interval_sec must be <= 90, got %v", out.HeartbeatIntervalSec)
	}
	if out.MissedPongLimit < 1 {
		return badf(p+".missed_pong_limit", "missed_pong_limit must be >= 1, got %v", out.MissedPongLimit)
	}
	if err := checkLogSeq(out.LogSeq, p+".log_seq"); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "ready".
func (ServerReady) WireTag() string { return "ready" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerReady) MarshalJSON() ([]byte, error) {
	type alias ServerReady
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "ready", alias: alias(v)})
}

func (ServerReady) isServerFrame() {}

// APPLICATION-level heartbeat, sent in both directions. Deliberately not the WebSocket
// protocol's own ping/pong control frames: those are handled inside the transport
// stack, are not observable from application code in a browser at all, and can be
// answered by an intermediary. R1 requires a heartbeat observable from both ends,
// which means it has to be a data frame.
type Ping struct {
	// Echoed verbatim in the matching `pong`. Matching by id rather than by arrival order
	// is what makes a missed pong countable — with unmatched pings you cannot tell a lost
	// pong from a slow one.
	ID string     `json:"id"`
	At *Timestamp `json:"at,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a Ping: required fields must be
// present, and every constrained value is checked against the schema.
func (v *Ping) UnmarshalJSON(b []byte) error {
	return v.decode(b, "Ping", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *Ping) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID *string    `json:"id"`
		At *Timestamp `json:"at"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out Ping
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.At != nil {
		out.At = s.At
	}
	if utf8.RuneCountInString(out.ID) < 1 {
		return badf(p+".id", "id must be at least 1 characters, got %d", utf8.RuneCountInString(out.ID))
	}
	if out.At != nil {
		if err := checkTimestamp(*out.At, p+".at"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "ping".
func (Ping) WireTag() string { return "ping" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v Ping) MarshalJSON() ([]byte, error) {
	type alias Ping
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "ping", alias: alias(v)})
}

func (Ping) isClientFrame() {}

func (Ping) isServerFrame() {}

type Pong struct {
	// The id of the ping being answered, verbatim.
	ID string     `json:"id"`
	At *Timestamp `json:"at,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a Pong: required fields must be
// present, and every constrained value is checked against the schema.
func (v *Pong) UnmarshalJSON(b []byte) error {
	return v.decode(b, "Pong", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *Pong) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID *string    `json:"id"`
		At *Timestamp `json:"at"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out Pong
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.At != nil {
		out.At = s.At
	}
	if utf8.RuneCountInString(out.ID) < 1 {
		return badf(p+".id", "id must be at least 1 characters, got %d", utf8.RuneCountInString(out.ID))
	}
	if out.At != nil {
		if err := checkTimestamp(*out.At, p+".at"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "pong".
func (Pong) WireTag() string { return "pong" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v Pong) MarshalJSON() ([]byte, error) {
	type alias Pong
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "pong", alias: alias(v)})
}

func (Pong) isClientFrame() {}

func (Pong) isServerFrame() {}

type OutboundAttachment struct {
	Kind string `json:"kind"`
	// Handle returned by the upload endpoint. The client sends this, never the media:
	// dimensions, duration, peaks, EXIF stripping and the blurhash are all computed
	// server-side on ingest, so the client cannot report them and cannot get them wrong.
	// For kind `link`, the handle comes from `POST /link-previews`.
	UploadID Uuid `json:"upload_id"`
}

// UnmarshalJSON decodes and VALIDATES a OutboundAttachment: required fields must be
// present, and every constrained value is checked against the schema.
func (v *OutboundAttachment) UnmarshalJSON(b []byte) error {
	return v.decode(b, "OutboundAttachment", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *OutboundAttachment) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Kind     *string `json:"kind"`
		UploadID *Uuid   `json:"upload_id"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out OutboundAttachment
	if s.Kind == nil {
		return badf(p+".kind", "required field is missing")
	}
	out.Kind = *s.Kind
	if s.UploadID == nil {
		return badf(p+".upload_id", "required field is missing")
	}
	out.UploadID = *s.UploadID
	if !oneOf(out.Kind, []string{"voice", "image", "link"}) {
		return badf(p+".kind", "expected one of %s, got %q", "voice|image|link", out.Kind)
	}
	if err := checkUuid(out.UploadID, p+".upload_id"); err != nil {
		return err
	}
	*v = out
	return nil
}

// `POST /link-previews` (CANT-308): ask the server to fetch the page of a URL being
// composed and return a card the send can bind. Client-authored; the server answers
// 204 for every failure of the fetch itself, so the endpoint is not an oracle for
// which internal addresses exist.
type LinkPreviewRequest struct {
	// The http or https URL the member is composing. Ports other than 80 and 443, userinfo
	// and non-http(s) schemes are a 400.
	URL string `json:"url"`
}

// UnmarshalJSON decodes and VALIDATES a LinkPreviewRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *LinkPreviewRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "LinkPreviewRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *LinkPreviewRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		URL *string `json:"url"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out LinkPreviewRequest
	if s.URL == nil {
		return badf(p+".url", "required field is missing")
	}
	out.URL = *s.URL
	if utf8.RuneCountInString(out.URL) > 2048 {
		return badf(p+".url", "url must be at most 2048 characters, got %d", utf8.RuneCountInString(out.URL))
	}
	*v = out
	return nil
}

// `200` from `POST /link-previews`: a card exists. Any other outcome of the fetch is
// `204 No Content` with no body.
type LinkPreviewResponse struct {
	// A single-use, uploader-bound handle. The send names it as {kind: "link", upload_id};
	// a handle that no longer resolves is upload_not_found, as for any attachment.
	UploadID Uuid `json:"upload_id"`
	// The card the message will carry, as the server will freeze it.
	Preview LinkAttachment `json:"preview"`
}

// UnmarshalJSON decodes and VALIDATES a LinkPreviewResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *LinkPreviewResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "LinkPreviewResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *LinkPreviewResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		UploadID *Uuid            `json:"upload_id"`
		Preview  *json.RawMessage `json:"preview"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out LinkPreviewResponse
	if s.UploadID == nil {
		return badf(p+".upload_id", "required field is missing")
	}
	out.UploadID = *s.UploadID
	if s.Preview == nil {
		return badf(p+".preview", "required field is missing")
	}
	if err := out.Preview.decode(*s.Preview, p+".preview", side); err != nil {
		return err
	}
	if err := checkUuid(out.UploadID, p+".upload_id"); err != nil {
		return err
	}
	*v = out
	return nil
}

type ClientSend struct {
	// The idempotency key, generated by the client once per logical message and REUSED
	// verbatim on every retry. Same pattern as Switchyard. The server deduplicates on
	// (account, client_id) and answers a duplicate with the original `ack`, so a retry
	// after an ambiguous failure is free and safe — which is what makes an offline outbox
	// correct rather than hopeful.
	//
	// A client that mints a fresh key on retry has re-implemented double-sending.
	ClientID       Uuid                 `json:"client_id"`
	ConversationID Uuid                 `json:"conversation_id"`
	Text           *string              `json:"text,omitempty"`
	Attachments    []OutboundAttachment `json:"attachments,omitempty"`
	// Just the id — the server builds the whole ReplyRef from the live source message, so
	// the preview is never a stale copy taken at send time.
	ReplyToMessageID *Uuid `json:"reply_to_message_id,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a ClientSend: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ClientSend) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ClientSend", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ClientSend) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ClientID         *Uuid              `json:"client_id"`
		ConversationID   *Uuid              `json:"conversation_id"`
		Text             *string            `json:"text"`
		Attachments      *[]json.RawMessage `json:"attachments"`
		ReplyToMessageID *Uuid              `json:"reply_to_message_id"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ClientSend
	if s.ClientID == nil {
		return badf(p+".client_id", "required field is missing")
	}
	out.ClientID = *s.ClientID
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.Text != nil {
		out.Text = s.Text
	}
	if s.Attachments != nil {
		out.Attachments = make([]OutboundAttachment, len(*s.Attachments))
		for i, raw := range *s.Attachments {
			if err := out.Attachments[i].decode(raw, fmt.Sprintf("%s[%d]", p+".attachments", i), side); err != nil {
				return err
			}
		}
	}
	if s.ReplyToMessageID != nil {
		out.ReplyToMessageID = s.ReplyToMessageID
	}
	if err := checkUuid(out.ClientID, p+".client_id"); err != nil {
		return err
	}
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	if out.ReplyToMessageID != nil {
		if err := checkUuid(*out.ReplyToMessageID, p+".reply_to_message_id"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "send".
func (ClientSend) WireTag() string { return "send" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ClientSend) MarshalJSON() ([]byte, error) {
	type alias ClientSend
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "send", alias: alias(v)})
}

func (ClientSend) isClientFrame() {}

// The other half of the send/ack pair. Receiving this moves the outbox entry from
// `sending` to `sent` and fixes its seq.
type ServerAck struct {
	// The key from the `send` this answers.
	ClientID       Uuid   `json:"client_id"`
	MessageID      Uuid   `json:"message_id"`
	ConversationID Uuid   `json:"conversation_id"`
	Seq            Seq    `json:"seq"`
	LogSeq         LogSeq `json:"log_seq"`
	// The server's timestamp for the message. Authoritative — the client's own send time
	// is never persisted, so two devices with different clocks cannot order a conversation
	// differently.
	At Timestamp `json:"at"`
	// True when this ack replays an earlier send with the same `client_id`. The client
	// treats it identically; it exists so the deduplication path is observable in logs and
	// in R1's zero-duplication test rather than being invisibly correct.
	Duplicate *bool `json:"duplicate,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a ServerAck: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerAck) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerAck", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerAck) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ClientID       *Uuid      `json:"client_id"`
		MessageID      *Uuid      `json:"message_id"`
		ConversationID *Uuid      `json:"conversation_id"`
		Seq            *Seq       `json:"seq"`
		LogSeq         *LogSeq    `json:"log_seq"`
		At             *Timestamp `json:"at"`
		Duplicate      *bool      `json:"duplicate"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerAck
	if s.ClientID == nil {
		return badf(p+".client_id", "required field is missing")
	}
	out.ClientID = *s.ClientID
	if s.MessageID == nil {
		return badf(p+".message_id", "required field is missing")
	}
	out.MessageID = *s.MessageID
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.Seq == nil {
		return badf(p+".seq", "required field is missing")
	}
	out.Seq = *s.Seq
	if s.LogSeq == nil {
		return badf(p+".log_seq", "required field is missing")
	}
	out.LogSeq = *s.LogSeq
	if s.At == nil {
		return badf(p+".at", "required field is missing")
	}
	out.At = *s.At
	if s.Duplicate != nil {
		out.Duplicate = s.Duplicate
	}
	if err := checkUuid(out.ClientID, p+".client_id"); err != nil {
		return err
	}
	if err := checkUuid(out.MessageID, p+".message_id"); err != nil {
		return err
	}
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	if err := checkSeq(out.Seq, p+".seq"); err != nil {
		return err
	}
	if err := checkLogSeq(out.LogSeq, p+".log_seq"); err != nil {
		return err
	}
	if err := checkTimestamp(out.At, p+".at"); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "ack".
func (ServerAck) WireTag() string { return "ack" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerAck) MarshalJSON() ([]byte, error) {
	type alias ServerAck
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "ack", alias: alias(v)})
}

func (ServerAck) isServerFrame() {}

// Introduces a conversation, wrapping the existing `Conversation` record. Emitted to
// every attached member session when a conversation's FIRST MESSAGE is delivered,
// IMMEDIATELY BEFORE THAT `message` FRAME ON THE SAME SESSION, carrying the same
// record `/sync` serves, as of the fan-out's snapshot. A RECORD FOR AN ID THE CLIENT
// ALREADY HOLDS REPLACES IT. The introduction over-fires by design, and a second
// record is not a change signal. NOT A FRESHNESS CHANNEL. A later rename, membership
// change or `muted` change is not re-served here — only at the next catch-up. MOVES NO
// CURSOR, like every frame in this union, and MAY ARRIVE BEFORE `ready`.
type ServerConversationFrame struct {
	Conversation Conversation `json:"conversation"`
}

// UnmarshalJSON decodes and VALIDATES a ServerConversationFrame: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerConversationFrame) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerConversationFrame", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerConversationFrame) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Conversation *json.RawMessage `json:"conversation"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerConversationFrame
	if s.Conversation == nil {
		return badf(p+".conversation", "required field is missing")
	}
	if err := out.Conversation.decode(*s.Conversation, p+".conversation", side); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "conversation".
func (ServerConversationFrame) WireTag() string { return "conversation" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerConversationFrame) MarshalJSON() ([]byte, error) {
	type alias ServerConversationFrame
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "conversation", alias: alias(v)})
}

func (ServerConversationFrame) isServerFrame() {}

// Introduces a user referenced by a conversation's first message, wrapping the
// existing `User` record. Emitted to every attached member session when a
// conversation's FIRST MESSAGE is delivered, IMMEDIATELY BEFORE THAT `message` FRAME
// ON THE SAME SESSION, carrying the same record `/sync` serves, as of the fan-out's
// snapshot. A RECORD FOR AN ID THE CLIENT ALREADY HOLDS REPLACES IT. The introduction
// over-fires by design, and a second record is not a change signal. NOT A FRESHNESS
// CHANNEL. A later rename, membership change or `muted` change is not re-served here —
// only at the next catch-up. MOVES NO CURSOR, like every frame in this union, and MAY
// ARRIVE BEFORE `ready`.
type ServerUserFrame struct {
	User User `json:"user"`
}

// UnmarshalJSON decodes and VALIDATES a ServerUserFrame: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerUserFrame) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerUserFrame", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerUserFrame) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		User *json.RawMessage `json:"user"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerUserFrame
	if s.User == nil {
		return badf(p+".user", "required field is missing")
	}
	if err := out.User.decode(*s.User, p+".user", side); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "user".
func (ServerUserFrame) WireTag() string { return "user" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerUserFrame) MarshalJSON() ([]byte, error) {
	type alias ServerUserFrame
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "user", alias: alias(v)})
}

func (ServerUserFrame) isServerFrame() {}

// Carries the WHOLE message, deliberately. IDEA-23 is explicit that this must not
// degrade into a ping that makes the client go and fetch: that doubles latency on
// every message in the steady state. The internal Postgres NOTIFY payload between
// server instances is a different layer and never appears on this wire — it carries
// only ids (conversation_id, seq) for a first delivery, or (conversation_id, user_id,
// before, after) for a receipt's live re-emission of this same frame — with a `batch`
// id added when a deactivation or reactivation raises one per room, which is how the
// server bounds that one commit's burst to an author (CANT-146) — either way under its
// 8000-byte cap. A re-emission is this frame again, with an updated state and read_by
// and the row's original log_seq; nothing distinguishes it from a first delivery
// except that a client has seen its id before.
type ServerMessageFrame struct {
	Message Message `json:"message"`
}

// UnmarshalJSON decodes and VALIDATES a ServerMessageFrame: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerMessageFrame) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerMessageFrame", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerMessageFrame) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Message *json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerMessageFrame
	if s.Message == nil {
		return badf(p+".message", "required field is missing")
	}
	if err := out.Message.decode(*s.Message, p+".message", side); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "message".
func (ServerMessageFrame) WireTag() string { return "message" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerMessageFrame) MarshalJSON() ([]byte, error) {
	type alias ServerMessageFrame
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "message", alias: alias(v)})
}

func (ServerMessageFrame) isServerFrame() {}

type ServerReceipt struct {
	ConversationID Uuid `json:"conversation_id"`
	UserID         Uuid `json:"user_id"`
	// Read receipts are a high-water mark, never per-message. One frame settles an
	// arbitrary backlog and they cannot arrive out of order in a way that matters, since a
	// lower mark than one already held is simply discarded.
	UpToSeq Seq `json:"up_to_seq"`
}

// UnmarshalJSON decodes and VALIDATES a ServerReceipt: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerReceipt) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerReceipt", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerReceipt) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ConversationID *Uuid `json:"conversation_id"`
		UserID         *Uuid `json:"user_id"`
		UpToSeq        *Seq  `json:"up_to_seq"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerReceipt
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.UserID == nil {
		return badf(p+".user_id", "required field is missing")
	}
	out.UserID = *s.UserID
	if s.UpToSeq == nil {
		return badf(p+".up_to_seq", "required field is missing")
	}
	out.UpToSeq = *s.UpToSeq
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	if err := checkUuid(out.UserID, p+".user_id"); err != nil {
		return err
	}
	if err := checkSeq(out.UpToSeq, p+".up_to_seq"); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "receipt".
func (ServerReceipt) WireTag() string { return "receipt" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerReceipt) MarshalJSON() ([]byte, error) {
	type alias ServerReceipt
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "receipt", alias: alias(v)})
}

func (ServerReceipt) isServerFrame() {}

type ClientRead struct {
	ConversationID Uuid `json:"conversation_id"`
	UpToSeq        Seq  `json:"up_to_seq"`
}

// UnmarshalJSON decodes and VALIDATES a ClientRead: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ClientRead) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ClientRead", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ClientRead) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ConversationID *Uuid `json:"conversation_id"`
		UpToSeq        *Seq  `json:"up_to_seq"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ClientRead
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.UpToSeq == nil {
		return badf(p+".up_to_seq", "required field is missing")
	}
	out.UpToSeq = *s.UpToSeq
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	if err := checkSeq(out.UpToSeq, p+".up_to_seq"); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "read".
func (ClientRead) WireTag() string { return "read" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ClientRead) MarshalJSON() ([]byte, error) {
	type alias ClientRead
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "read", alias: alias(v)})
}

func (ClientRead) isClientFrame() {}

type ClientTyping struct {
	ConversationID Uuid        `json:"conversation_id"`
	State          TypingState `json:"state"`
}

// UnmarshalJSON decodes and VALIDATES a ClientTyping: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ClientTyping) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ClientTyping", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ClientTyping) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ConversationID *Uuid        `json:"conversation_id"`
		State          *TypingState `json:"state"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ClientTyping
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.State == nil {
		return badf(p+".state", "required field is missing")
	}
	out.State = *s.State
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	if err := checkTypingState(out.State, p+".state"); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "typing".
func (ClientTyping) WireTag() string { return "typing" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ClientTyping) MarshalJSON() ([]byte, error) {
	type alias ClientTyping
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "typing", alias: alias(v)})
}

func (ClientTyping) isClientFrame() {}

type ServerTyping struct {
	ConversationID Uuid `json:"conversation_id"`
	// Who is currently typing, IN THE ORDER THEY STARTED. The order is normative because
	// spec card F's naming rule depends on it: one person is a first name, two or three
	// are comma-separated in start order, four or more collapse to "Several people"
	// because past three the list churns faster than it can be read. Sorting this list in
	// a client silently changes the rendered string, which is exactly the kind of
	// divergence R4 exists to prevent — the rule is shared, so its input has to be too.
	UserIds []Uuid `json:"user_ids"`
}

// UnmarshalJSON decodes and VALIDATES a ServerTyping: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerTyping) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerTyping", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerTyping) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ConversationID *Uuid   `json:"conversation_id"`
		UserIds        *[]Uuid `json:"user_ids"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerTyping
	if s.ConversationID == nil {
		return badf(p+".conversation_id", "required field is missing")
	}
	out.ConversationID = *s.ConversationID
	if s.UserIds == nil {
		return badf(p+".user_ids", "required field is missing")
	}
	out.UserIds = *s.UserIds
	if err := checkUuid(out.ConversationID, p+".conversation_id"); err != nil {
		return err
	}
	for i0, v0 := range out.UserIds {
		_ = i0
		if err := checkUuid(v0, fmt.Sprintf("%s[%d]", p+".user_ids", i0)); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "typing".
func (ServerTyping) WireTag() string { return "typing" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerTyping) MarshalJSON() ([]byte, error) {
	type alias ServerTyping
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "typing", alias: alias(v)})
}

func (ServerTyping) isServerFrame() {}

type ServerError struct {
	Code ErrorCode `json:"code"`
	// Human-readable, for logs and for the inline error on a failed send. The canvas shows
	// send failures inline on the message, never as a toast.
	Message string `json:"message"`
	// Whether re-sending the identical frame could succeed. This is the server's
	// judgement, not the client's guess: `rate_limited` is retryable, `not_a_member` is
	// not, and a client that retried the latter forever would look exactly like a client
	// with no error handling.
	Retryable bool `json:"retryable"`
	// Present when the error is attributable to a specific `send`, so the right outbox
	// entry goes to `failed` instead of all of them.
	ClientID      *Uuid  `json:"client_id,omitempty"`
	RetryAfterSec *int64 `json:"retry_after_sec,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a ServerError: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerError) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerError", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerError) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Code          *ErrorCode `json:"code"`
		Message       *string    `json:"message"`
		Retryable     *bool      `json:"retryable"`
		ClientID      *Uuid      `json:"client_id"`
		RetryAfterSec *int64     `json:"retry_after_sec"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerError
	if s.Code == nil {
		return badf(p+".code", "required field is missing")
	}
	out.Code = *s.Code
	if s.Message == nil {
		return badf(p+".message", "required field is missing")
	}
	out.Message = *s.Message
	if s.Retryable == nil {
		return badf(p+".retryable", "required field is missing")
	}
	out.Retryable = *s.Retryable
	if s.ClientID != nil {
		out.ClientID = s.ClientID
	}
	if s.RetryAfterSec != nil {
		out.RetryAfterSec = s.RetryAfterSec
	}
	if side == sideClient {
		out.Code = clientErrorCode(out.Code)
	} else if err := checkErrorCode(out.Code, p+".code"); err != nil {
		return err
	}
	if out.ClientID != nil {
		if err := checkUuid(*out.ClientID, p+".client_id"); err != nil {
			return err
		}
	}
	if out.RetryAfterSec != nil {
		if *out.RetryAfterSec < 0 {
			return badf(p+".retry_after_sec", "retry_after_sec must be >= 0, got %v", *out.RetryAfterSec)
		}
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "error".
func (ServerError) WireTag() string { return "error" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerError) MarshalJSON() ([]byte, error) {
	type alias ServerError
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "error", alias: alias(v)})
}

func (ServerError) isServerFrame() {}

// The gap since what this session last delivered could not be streamed exactly — it
// exceeded the bound, or a conversation, member or user changed inside it — and the
// client must catch up over `/sync` from its cursor. NEVER SENT IN ANSWER TO A HELLO:
// a hello is answered by `ready` alone (CANT-24). Naming this as its own frame rather
// than letting the client infer it from a short stream is deliberate: silent partial
// resume is how a client ends up confidently missing messages. Catch-up is re-entrant:
// it ends at the first `/sync` page reporting `has_more: false` whose request was
// issued AFTER this frame arrived, because a page requested before it may be bounded
// by a head below this frame's `log_seq` (CANT-24 client obligation 3).
type ServerResyncRequired struct {
	Reason ResyncReason `json:"reason"`
	// The server's current head, so the client knows what it is syncing towards.
	LogSeq LogSeq `json:"log_seq"`
}

// UnmarshalJSON decodes and VALIDATES a ServerResyncRequired: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ServerResyncRequired) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ServerResyncRequired", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ServerResyncRequired) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Reason *ResyncReason `json:"reason"`
		LogSeq *LogSeq       `json:"log_seq"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ServerResyncRequired
	if s.Reason == nil {
		return badf(p+".reason", "required field is missing")
	}
	out.Reason = *s.Reason
	if s.LogSeq == nil {
		return badf(p+".log_seq", "required field is missing")
	}
	out.LogSeq = *s.LogSeq
	if side == sideClient {
		out.Reason = clientResyncReason(out.Reason)
	} else if err := checkResyncReason(out.Reason, p+".reason"); err != nil {
		return err
	}
	if err := checkLogSeq(out.LogSeq, p+".log_seq"); err != nil {
		return err
	}
	*v = out
	return nil
}

// WireTag returns the discriminator value "resync_required".
func (ServerResyncRequired) WireTag() string { return "resync_required" }

// MarshalJSON injects the constant "type" tag, so the tag cannot be
// forgotten at a call site or set to something the schema does not allow.
func (v ServerResyncRequired) MarshalJSON() ([]byte, error) {
	type alias ServerResyncRequired
	return json.Marshal(struct {
		T string `json:"type"`
		alias
	}{T: "resync_required", alias: alias(v)})
}

func (ServerResyncRequired) isServerFrame() {}

// Response to `GET /sync?after=<log_seq>&limit=<n>`. The RECONNECT AND CATCH-UP path,
// not the steady state — steady state is a `message` frame over the socket. Applying a
// page is idempotent: every message carries its own seq and id, so replaying an
// overlapping page cannot duplicate anything, which is what makes reconnection a query
// rather than a guess. THE CURSOR MOVES ONLY ON A PAGE OF THIS RESPONSE (CANT-24
// ruling 5): a `message` frame over the socket never moves it, because the socket
// cannot carry what this response carries, and a cursor is a promise that everything
// below it was received. CONVERSATION AND USER CHANGES ARE NOT DELIVERED OVER THE
// SOCKET IN WIRE VERSION 1 — a rename, a membership change or `muted` reaches a client
// only on its next `/sync`, and because the cursor moves only here, the next `/sync`
// always covers them. A receipt from another of the viewer's devices attached to THE
// SAME INSTANCE is a live exception, not deferred: `Hub.read` broadcasts a `receipt`
// to every attached session of every member with no exclusion (CANT-107), the origin
// user's own other devices included — but a `Hub` holds only the sessions attached to
// its own instance, so a device attached to a different instance still learns the mark
// at its next `/sync`, from the member marker `MarkRead` bumps. `ServerFrame` carries
// `conversation` and `user` frames (CANT-113) and the hub EMITS them (CANT-114): a
// conversation and its members are introduced on that conversation's FIRST message,
// immediately before that `message` frame on the same session, so a live client is
// never handed a message naming a conversation it has never held. That is an
// INTRODUCTION AND NOT A FRESHNESS CHANNEL — every LATER change to a conversation or a
// user record reaches a client only on its next `/sync`, so this response remains the
// general path for both records, and in wire version 1 it is also the resume.
type SyncResponse struct {
	// The cursor to send on the NEXT call. Always the caller's new high-water mark — not
	// the server's head, which may be further along when `has_more` is true. Deriving this
	// client-side by maxing over `messages` is wrong the moment a page contains no
	// messages the client can see.
	LogSeq LogSeq `json:"log_seq"`
	// Ascending by log_seq. The ordering is normative so a client can apply the page as a
	// stream and stop anywhere without leaving a hole behind its cursor.
	Messages []Message `json:"messages"`
	// Every conversation touched by this page, plus any whose metadata changed — head_seq,
	// first_unread_seq, membership. A client learns about a brand-new conversation here,
	// which is why the sync cursor cannot be a per-conversation map.
	Conversations []Conversation `json:"conversations"`
	// Every user referenced by this page — as a message author, a reply's author, or a
	// member of a returned conversation.
	//
	// Without this there is NO path from `author_id` to a display name, and both clients
	// would have to invent one. Messages carry ids rather than embedded authors so a
	// rename lands everywhere at once instead of being frozen into every message ever
	// sent; this array is the other half of that decision, and omitting it would have made
	// the id-only design unusable rather than normalised.
	//
	// Send the full record whenever a user first appears on a page or their name or
	// initials changed. Clients cache by id and treat a later record as authoritative.
	Users []User `json:"users"`
	// Call again with the returned `log_seq`. The resync UI renders numeric progress
	// rather than a spinner, which is only possible because `Conversation.head_seq` says
	// what it is counting towards.
	HasMore    bool      `json:"has_more"`
	ServerTime Timestamp `json:"server_time"`
}

// UnmarshalJSON decodes and VALIDATES a SyncResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *SyncResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "SyncResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *SyncResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		LogSeq        *LogSeq            `json:"log_seq"`
		Messages      *[]json.RawMessage `json:"messages"`
		Conversations *[]json.RawMessage `json:"conversations"`
		Users         *[]json.RawMessage `json:"users"`
		HasMore       *bool              `json:"has_more"`
		ServerTime    *Timestamp         `json:"server_time"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out SyncResponse
	if s.LogSeq == nil {
		return badf(p+".log_seq", "required field is missing")
	}
	out.LogSeq = *s.LogSeq
	if s.Messages == nil {
		return badf(p+".messages", "required field is missing")
	}
	out.Messages = make([]Message, len(*s.Messages))
	for i, raw := range *s.Messages {
		if err := out.Messages[i].decode(raw, fmt.Sprintf("%s[%d]", p+".messages", i), side); err != nil {
			return err
		}
	}
	if s.Conversations == nil {
		return badf(p+".conversations", "required field is missing")
	}
	out.Conversations = make([]Conversation, len(*s.Conversations))
	for i, raw := range *s.Conversations {
		if err := out.Conversations[i].decode(raw, fmt.Sprintf("%s[%d]", p+".conversations", i), side); err != nil {
			return err
		}
	}
	if s.Users == nil {
		return badf(p+".users", "required field is missing")
	}
	out.Users = make([]User, len(*s.Users))
	for i, raw := range *s.Users {
		if err := out.Users[i].decode(raw, fmt.Sprintf("%s[%d]", p+".users", i), side); err != nil {
			return err
		}
	}
	if s.HasMore == nil {
		return badf(p+".has_more", "required field is missing")
	}
	out.HasMore = *s.HasMore
	if s.ServerTime == nil {
		return badf(p+".server_time", "required field is missing")
	}
	out.ServerTime = *s.ServerTime
	if err := checkLogSeq(out.LogSeq, p+".log_seq"); err != nil {
		return err
	}
	if err := checkTimestamp(out.ServerTime, p+".server_time"); err != nil {
		return err
	}
	*v = out
	return nil
}

// `POST /enroll` — a new install redeeming its enrollment token. The only
// unauthenticated credential-minting request this service has.
//
// CANT-28. Every refusal of it answers identically — unknown token, expired, already
// redeemed, deactivated account — so that a prober learns nothing from the response
// about which of those it hit. A server that issues tokens to signed-in devices
// (`DeviceEnrollmentResponse`) MUST also refuse one whose minting device has since
// been revoked, with that same answer (CANT-366). The log distinguishes the causes.
type EnrollRequest struct {
	// The bootstrap credential, redeemable exactly once. It is issued through the
	// provisioning surface (Purser's Provision, or a host command) — R6: at provisioning
	// time the person has zero devices, so this is the only credential that can exist —
	// and it is one string, which is what lets Purser stay out of the device model
	// entirely. A server that offers `POST /devices/enrollment` also issues one to a
	// signed-in person adding a device (`DeviceEnrollmentResponse.enrollment_token`); it
	// is redeemed the same way.
	EnrollmentToken Token `json:"enrollment_token"`
	// What this install should be called in the device list. A revocation list is unusable
	// if the rows do not say which phone they are, which is why `devices.name` is NOT NULL
	// and why this is required rather than defaulted server-side to something like
	// "unknown device".
	//
	// Not length-bounded here, on purpose rather than by a gap: CANT-106 closed the hole
	// this paragraph used to describe, where a property-level `minLength` would have been
	// silently ignored — the generators now enforce `pattern`, `minimum`, `maximum`,
	// `minLength` and `maxLength` on an object property exactly as they already did on a
	// named alias like `Token`. Putting a bound on the wire now means every language
	// enforces it forever, which is the wrong home for `MaxDeviceNameBytes`
	// (`internal/store/tokens.go`): a server policy number, not a protocol invariant, free
	// to change without touching this schema or `x-wire-version`. The bound stays a server
	// refusal with a test behind it instead.
	DeviceName string `json:"device_name"`
}

// UnmarshalJSON decodes and VALIDATES a EnrollRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *EnrollRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "EnrollRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *EnrollRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		EnrollmentToken *Token  `json:"enrollment_token"`
		DeviceName      *string `json:"device_name"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out EnrollRequest
	if s.EnrollmentToken == nil {
		return badf(p+".enrollment_token", "required field is missing")
	}
	out.EnrollmentToken = *s.EnrollmentToken
	if s.DeviceName == nil {
		return badf(p+".device_name", "required field is missing")
	}
	out.DeviceName = *s.DeviceName
	if err := checkToken(out.EnrollmentToken, p+".enrollment_token"); err != nil {
		return err
	}
	*v = out
	return nil
}

// `POST /enroll` — the first credential pair, returned exactly once. The plaintext
// tokens are in this response and nowhere else: the server keeps only hashes, so a
// client that loses this body enrolls again rather than recovering it.
type EnrollResponse struct {
	// Who this device now speaks as. The client needs it before its first `/sync` page,
	// because `Message.author_id` is the only thing that distinguishes a message you wrote
	// from one you did not — and every read-state rule in the protocol turns on that
	// distinction.
	UserID Uuid `json:"user_id"`
	// This install's identity, minted here and stable for its life. It is what
	// `ClientHello.device_id` carries and what a revocation names, so the enrollment
	// response is the one place a client learns it.
	DeviceID Uuid `json:"device_id"`
	// Presented on every authenticated request, and on the socket upgrade as the second
	// `Sec-WebSocket-Protocol` value. Opaque: the server stores a hash and looks it up
	// (ruling 0), so revocation takes effect on the next request rather than at the next
	// expiry.
	AccessToken Token `json:"access_token"`
	// When the access token stops being accepted. Served rather than left for the client
	// to compute from a lifetime it hard-codes, which is how the two drift apart when the
	// lifetime changes.
	//
	// Under ruling 2 this does NOT bound a live socket: a session authorized at accept
	// outlives the credential that opened it, and is ended by revocation rather than by
	// expiry.
	AccessExpiresAt Timestamp `json:"access_expires_at"`
	// Exchanged for the next access token, one per device. Single-use: presenting it
	// yields a new pair and marks this one replaced, so a second presentation of the same
	// string is refused. CANT-29 owns what happens next — a replay invalidates the family
	// rather than just the request.
	RefreshToken Token `json:"refresh_token"`
	// When the refresh token stops being exchangeable, after which the device enrolls
	// again. Long enough that a phone in normal use never re-authenticates; short enough
	// that a device forgotten in a drawer falls out of the account on its own.
	RefreshExpiresAt Timestamp `json:"refresh_expires_at"`
}

// UnmarshalJSON decodes and VALIDATES a EnrollResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *EnrollResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "EnrollResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *EnrollResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		UserID           *Uuid      `json:"user_id"`
		DeviceID         *Uuid      `json:"device_id"`
		AccessToken      *Token     `json:"access_token"`
		AccessExpiresAt  *Timestamp `json:"access_expires_at"`
		RefreshToken     *Token     `json:"refresh_token"`
		RefreshExpiresAt *Timestamp `json:"refresh_expires_at"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out EnrollResponse
	if s.UserID == nil {
		return badf(p+".user_id", "required field is missing")
	}
	out.UserID = *s.UserID
	if s.DeviceID == nil {
		return badf(p+".device_id", "required field is missing")
	}
	out.DeviceID = *s.DeviceID
	if s.AccessToken == nil {
		return badf(p+".access_token", "required field is missing")
	}
	out.AccessToken = *s.AccessToken
	if s.AccessExpiresAt == nil {
		return badf(p+".access_expires_at", "required field is missing")
	}
	out.AccessExpiresAt = *s.AccessExpiresAt
	if s.RefreshToken == nil {
		return badf(p+".refresh_token", "required field is missing")
	}
	out.RefreshToken = *s.RefreshToken
	if s.RefreshExpiresAt == nil {
		return badf(p+".refresh_expires_at", "required field is missing")
	}
	out.RefreshExpiresAt = *s.RefreshExpiresAt
	if err := checkUuid(out.UserID, p+".user_id"); err != nil {
		return err
	}
	if err := checkUuid(out.DeviceID, p+".device_id"); err != nil {
		return err
	}
	if err := checkToken(out.AccessToken, p+".access_token"); err != nil {
		return err
	}
	if err := checkTimestamp(out.AccessExpiresAt, p+".access_expires_at"); err != nil {
		return err
	}
	if err := checkToken(out.RefreshToken, p+".refresh_token"); err != nil {
		return err
	}
	if err := checkTimestamp(out.RefreshExpiresAt, p+".refresh_expires_at"); err != nil {
		return err
	}
	*v = out
	return nil
}

// `POST /refresh` — exchange a refresh token for the next pair. The device is
// identified BY the token rather than alongside it: a request that named its own
// device id would be asserting something the credential already proves, and the two
// could disagree.
//
// THE TYPE IS HERE AND THE HANDLER IS NOT. CANT-28 ruling 5 puts the handler in a
// sub-task of CANT-29 filed `review_mode: full`, so that rotation gets the same
// line-by-line read as the reuse detection built over it. The model is written in one
// place — this file — and only the handler moved.
type RefreshRequest struct {
	// The refresh token this device last received. Presenting one that has already been
	// exchanged is a replay, and CANT-29 answers it by invalidating the family rather than
	// the request.
	RefreshToken Token `json:"refresh_token"`
	// OPTIONAL. The refresh token the client PROPOSES the server issue as this one's
	// successor — 32 bytes from the client's own CSPRNG in the Token encoding, generated
	// fresh for each refresh token and never derived from anything (CANT-31 ruling 1,
	// CANT-125).
	//
	// IT EXISTS FOR THE LOST RESPONSE. A rotation that commits and whose response dies on
	// the way back leaves the client holding a spent token and not knowing its successor.
	// A client that proposed the successor already knows it: it persists the proposal
	// before sending, and after an unknown outcome presents the proposal as its newest
	// token. Retrying the spent token is then safe too, provided the retry carries THE
	// SAME proposal — a racing commit collides on the stored hash instead of forking the
	// family.
	//
	// THE RESPONSE IS STILL AUTHORITATIVE. A server that honours the proposal returns it
	// as `refresh_token`; a server that predates this field ignores it and mints its own,
	// and the client adopts whatever `refresh_token` says — never its own proposal on
	// faith.
	//
	// A proposal that collides with a token the server already holds is answered `503`,
	// never `401`, and THE BODY'S `retry` SAYS WHICH OF TWO OPPOSITE THINGS TO DO.
	// `fresh_proposal`: the presented token is still good and the proposal was the problem
	// — send the same token with a newly minted proposal; `Retry-After` says when.
	// `present_proposal`: the presented token was ALREADY rotated into this proposal,
	// moments ago — stop presenting it and present the proposal, which is now the refresh
	// token. That answer carries no `Retry-After`, because repeating the request is the
	// one wrong move: once the reuse grace window passes, the same bytes are a spent token
	// presented late, which is a replay and invalidates the family. A `503` whose `retry`
	// is absent or unrecognised is an unknown outcome.
	//
	// CANT-74 DIRECTION: client-authored and additive, and safe by this schema's own
	// convention — unknown fields are ignored by decoders, never rejected. A server that
	// predates the field therefore ignores it rather than refusing the request, which is
	// the only order a new REQUEST field can meet an old peer in. It carries a Token and
	// no enum, so there is no value for the server to be closed over. `x-wire-version`
	// stays 1.
	ProposedRefreshToken *Token `json:"proposed_refresh_token,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a RefreshRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *RefreshRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "RefreshRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *RefreshRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		RefreshToken         *Token `json:"refresh_token"`
		ProposedRefreshToken *Token `json:"proposed_refresh_token"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out RefreshRequest
	if s.RefreshToken == nil {
		return badf(p+".refresh_token", "required field is missing")
	}
	out.RefreshToken = *s.RefreshToken
	if s.ProposedRefreshToken != nil {
		out.ProposedRefreshToken = s.ProposedRefreshToken
	}
	if err := checkToken(out.RefreshToken, p+".refresh_token"); err != nil {
		return err
	}
	if out.ProposedRefreshToken != nil {
		if err := checkToken(*out.ProposedRefreshToken, p+".proposed_refresh_token"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// `POST /refresh` — the next pair. THE REFRESH TOKEN IS ALWAYS NEW: this exchange
// rotates, so a client that keeps presenting the one it started with is refused on its
// second call. A response that returned the same refresh token would be a non-rotating
// credential wearing a rotating one's name, which is the shape CANT-28 exists to rule
// out.
type RefreshResponse struct {
	// Presented on every authenticated request, and on the socket upgrade as the second
	// `Sec-WebSocket-Protocol` value. Opaque: the server stores a hash and looks it up
	// (ruling 0), so revocation takes effect on the next request rather than at the next
	// expiry.
	AccessToken Token `json:"access_token"`
	// When the access token stops being accepted. Served rather than left for the client
	// to compute from a lifetime it hard-codes, which is how the two drift apart when the
	// lifetime changes.
	//
	// Under ruling 2 this does NOT bound a live socket: a session authorized at accept
	// outlives the credential that opened it, and is ended by revocation rather than by
	// expiry.
	AccessExpiresAt Timestamp `json:"access_expires_at"`
	// Exchanged for the next access token, one per device. Single-use: presenting it
	// yields a new pair and marks this one replaced, so a second presentation of the same
	// string is refused. CANT-29 owns what happens next — a replay invalidates the family
	// rather than just the request.
	RefreshToken Token `json:"refresh_token"`
	// When the refresh token stops being exchangeable, after which the device enrolls
	// again. Long enough that a phone in normal use never re-authenticates; short enough
	// that a device forgotten in a drawer falls out of the account on its own.
	RefreshExpiresAt Timestamp `json:"refresh_expires_at"`
}

// UnmarshalJSON decodes and VALIDATES a RefreshResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *RefreshResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "RefreshResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *RefreshResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		AccessToken      *Token     `json:"access_token"`
		AccessExpiresAt  *Timestamp `json:"access_expires_at"`
		RefreshToken     *Token     `json:"refresh_token"`
		RefreshExpiresAt *Timestamp `json:"refresh_expires_at"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out RefreshResponse
	if s.AccessToken == nil {
		return badf(p+".access_token", "required field is missing")
	}
	out.AccessToken = *s.AccessToken
	if s.AccessExpiresAt == nil {
		return badf(p+".access_expires_at", "required field is missing")
	}
	out.AccessExpiresAt = *s.AccessExpiresAt
	if s.RefreshToken == nil {
		return badf(p+".refresh_token", "required field is missing")
	}
	out.RefreshToken = *s.RefreshToken
	if s.RefreshExpiresAt == nil {
		return badf(p+".refresh_expires_at", "required field is missing")
	}
	out.RefreshExpiresAt = *s.RefreshExpiresAt
	if err := checkToken(out.AccessToken, p+".access_token"); err != nil {
		return err
	}
	if err := checkTimestamp(out.AccessExpiresAt, p+".access_expires_at"); err != nil {
		return err
	}
	if err := checkToken(out.RefreshToken, p+".refresh_token"); err != nil {
		return err
	}
	if err := checkTimestamp(out.RefreshExpiresAt, p+".refresh_expires_at"); err != nil {
		return err
	}
	*v = out
	return nil
}

// One device on an account, as its owner sees it.
//
// REVOKED DEVICES ARE IN THE LIST, and that is deliberate. A device row is never
// deleted — `devices.revoked_at` is a column precisely so that "was this device ever
// revoked, and when?" can be answered afterwards — so hiding revoked rows would
// discard the history the column exists to keep. A client renders them as revoked
// rather than omitting them.
//
// NO CREDENTIAL APPEARS HERE. A device is identified by its id; its tokens are never
// served, listed or counted.
type Device struct {
	// This install's identity, minted at enrollment and stable for its life. It is what
	// `ClientHello.device_id` carries and what a revocation names, so it is also what a
	// client sends back to revoke one.
	ID Uuid `json:"id"`
	// What this install called itself at enrollment — the `device_name` on
	// `EnrollRequest`. A revocation list is unusable if the rows do not say which phone
	// they are, which is why `devices.name` is NOT NULL and why enrollment refuses an
	// empty one.
	//
	// NOT LENGTH-BOUNDED HERE, on the same reasoning `EnrollRequest.device_name` records
	// for the identical value: the bound is `MaxDeviceNameBytes`, a server policy free to
	// change without touching this schema, and not a protocol invariant every generated
	// decoder should enforce forever.
	Name string `json:"name"`
	// When this device enrolled. The oldest-first ordering a device list has.
	// `last_seen_at` is the separate, coarser answer to whether an install is still in
	// use.
	CreatedAt Timestamp `json:"created_at"`
	// When this device was revoked, or ABSENT if it is still live. Absent-means-live
	// rather than a `revoked` boolean, because the moment is what a person reading the
	// list actually wants and a boolean would throw it away.
	RevokedAt *Timestamp `json:"revoked_at,omitempty"`
	// What kind of install this is, as the install reported it on its last launch.
	// Self-reported and display-only: nothing authorizes on it. Absent means the install
	// has never reported (an older build, or a device that has not launched since this
	// field existed), and a client renders that as a dash rather than guessing. A decoded
	// `unknown` (a kind a newer server added) renders the same dash, so TypeScript and
	// Dart draw it identically.
	Kind *DeviceKind `json:"kind,omitempty"`
	// A short label the install gave for itself on its last launch, such as `FIREFOX ·
	// LINUX` or `CATENARY 0.9`, for the person's own device list. Self-reported,
	// display-only and length-bounded by server policy (`MaxDeviceClientBytes`, not a
	// protocol invariant). Absent means never reported.
	Client *string `json:"client,omitempty"`
	// When this device last authenticated, to a precision of five minutes: the server
	// writes it at most once per five minutes per device. Absent means never seen. A
	// client holding a Device refreshes this by re-reading `GET /devices`; nothing
	// re-emits it over the socket and `/sync` does not carry it, so a held value is at
	// most the time since the client's last read plus five minutes old, and a bootstrap is
	// simply a fresh `GET /devices`. A client must not treat a stale value as a claim that
	// the device is idle.
	LastSeenAt *Timestamp `json:"last_seen_at,omitempty"`
	// The `id` of the device that asked for the token this device enrolled with, through
	// `POST /devices/enrollment`. It is a device on the same account, so it is in the same
	// list, revoked ones included. Fixed at enrollment. ABSENT for a device enrolled with
	// a token from the provisioning surface or a host command, for one enrolled before the
	// server recorded this, and from a server that does not record it, so absence says
	// nothing about who enrolled the device and a client draws nothing for it (CANT-366).
	AddedBy *Uuid `json:"added_by,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a Device: required fields must be
// present, and every constrained value is checked against the schema.
func (v *Device) UnmarshalJSON(b []byte) error {
	return v.decode(b, "Device", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *Device) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID         *Uuid       `json:"id"`
		Name       *string     `json:"name"`
		CreatedAt  *Timestamp  `json:"created_at"`
		RevokedAt  *Timestamp  `json:"revoked_at"`
		Kind       *DeviceKind `json:"kind"`
		Client     *string     `json:"client"`
		LastSeenAt *Timestamp  `json:"last_seen_at"`
		AddedBy    *Uuid       `json:"added_by"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out Device
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.Name == nil {
		return badf(p+".name", "required field is missing")
	}
	out.Name = *s.Name
	if s.CreatedAt == nil {
		return badf(p+".created_at", "required field is missing")
	}
	out.CreatedAt = *s.CreatedAt
	if s.RevokedAt != nil {
		out.RevokedAt = s.RevokedAt
	}
	if s.Kind != nil {
		out.Kind = s.Kind
	}
	if s.Client != nil {
		out.Client = s.Client
	}
	if s.LastSeenAt != nil {
		out.LastSeenAt = s.LastSeenAt
	}
	if s.AddedBy != nil {
		out.AddedBy = s.AddedBy
	}
	if err := checkUuid(out.ID, p+".id"); err != nil {
		return err
	}
	if err := checkTimestamp(out.CreatedAt, p+".created_at"); err != nil {
		return err
	}
	if out.RevokedAt != nil {
		if err := checkTimestamp(*out.RevokedAt, p+".revoked_at"); err != nil {
			return err
		}
	}
	if out.Kind != nil {
		if side == sideClient {
			*out.Kind = clientDeviceKind(*out.Kind)
		} else if err := checkDeviceKind(*out.Kind, p+".kind"); err != nil {
			return err
		}
	}
	if out.LastSeenAt != nil {
		if err := checkTimestamp(*out.LastSeenAt, p+".last_seen_at"); err != nil {
			return err
		}
	}
	if out.AddedBy != nil {
		if err := checkUuid(*out.AddedBy, p+".added_by"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// `GET /devices` — the caller's own devices.
//
// EMPTY IS AN ORDINARY ANSWER, not an error. A bot has no device and never enrolls
// one, so a bot token gets `{"devices": []}` rather than a refusal — a caller with
// nothing to list is a different thing from a caller who may not look.
type DeviceListResponse struct {
	// Every device on the CALLER'S OWN account, oldest first, revoked ones included. Never
	// another account's: this is a self-service surface and the caller's identity comes
	// from the credential, never from anything in the request.
	Devices []Device `json:"devices"`
	// True when this server would let this caller mint a token with `POST
	// /devices/enrollment`. ABSENT or false means no, which is what a server without the
	// route, or with it switched off, answers by omitting the field. A client offers an
	// add-a-device control only when this is true, and MUST NOT call that route to find
	// out, because a call that succeeds mints a real token and replaces any unused one. It
	// takes the value from each list it reads, so a later list that omits it withdraws an
	// earlier true; nothing re-emits it over the socket and `/sync` does not carry it
	// (CANT-366).
	CanAddDevice *bool `json:"can_add_device,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a DeviceListResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *DeviceListResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "DeviceListResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *DeviceListResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Devices      *[]json.RawMessage `json:"devices"`
		CanAddDevice *bool              `json:"can_add_device"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out DeviceListResponse
	if s.Devices == nil {
		return badf(p+".devices", "required field is missing")
	}
	out.Devices = make([]Device, len(*s.Devices))
	for i, raw := range *s.Devices {
		if err := out.Devices[i].decode(raw, fmt.Sprintf("%s[%d]", p+".devices", i), side); err != nil {
			return err
		}
	}
	if s.CanAddDevice != nil {
		out.CanAddDevice = s.CanAddDevice
	}
	*v = out
	return nil
}

// `POST /devices/enrollment` — a signed-in person asking for a token that enrolls
// another device on their own account. CANT-366.
//
// THIS DEFINES THE ANSWER, NOT THAT A GIVEN SERVER OFFERS THE ROUTE.
// `DeviceListResponse.can_add_device` is how a client learns that.
//
// A SERVER THAT OFFERS IT MUST take the account and the minting device from the access
// token and nothing else, so the request has no body and cannot name another person;
// make the token single-use; replace any unused enrollment token that person had, a
// pending invitation included; and answer with `Cache-Control: no-store`.
//
// BOTH THE TOKEN AND THE LINK ARE CREDENTIALS: whoever redeems one enrolls as that
// person. A client MUST NOT write either to storage, a log, a URL it navigates to, or
// its outbox.
type DeviceEnrollmentResponse struct {
	// The new device's enrollment token, redeemed at `POST /enroll` as
	// `EnrollRequest.enrollment_token`. Returned in this response and nowhere else: the
	// server keeps only its hash, so a person who loses it mints another.
	EnrollmentToken Token `json:"enrollment_token"`
	// When the token stops being redeemable. A client renders the time left from this and
	// never from a lifetime of its own.
	EnrollmentExpiresAt Timestamp `json:"enrollment_expires_at"`
	// The same token as an invitation link, `<origin>/#enroll=<token>`, meant to be copied
	// to the new install. `<origin>` is an `https` origin the server is configured with,
	// never one taken from the request, because the host a browser reached the server on
	// may not be one a phone can use. The token is in the fragment, which is not sent in
	// an HTTP request.
	Link string `json:"link"`
}

// UnmarshalJSON decodes and VALIDATES a DeviceEnrollmentResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *DeviceEnrollmentResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "DeviceEnrollmentResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *DeviceEnrollmentResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		EnrollmentToken     *Token     `json:"enrollment_token"`
		EnrollmentExpiresAt *Timestamp `json:"enrollment_expires_at"`
		Link                *string    `json:"link"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out DeviceEnrollmentResponse
	if s.EnrollmentToken == nil {
		return badf(p+".enrollment_token", "required field is missing")
	}
	out.EnrollmentToken = *s.EnrollmentToken
	if s.EnrollmentExpiresAt == nil {
		return badf(p+".enrollment_expires_at", "required field is missing")
	}
	out.EnrollmentExpiresAt = *s.EnrollmentExpiresAt
	if s.Link == nil {
		return badf(p+".link", "required field is missing")
	}
	out.Link = *s.Link
	if err := checkToken(out.EnrollmentToken, p+".enrollment_token"); err != nil {
		return err
	}
	if err := checkTimestamp(out.EnrollmentExpiresAt, p+".enrollment_expires_at"); err != nil {
		return err
	}
	*v = out
	return nil
}

// `PATCH /devices/{id}` — the caller renames one of their own devices and/or reports
// what it is. At least one field must be present (the server answers 400 otherwise).
// Every field is applied or none. A device that is not the caller's, does not exist or
// is revoked gets the same 204 as success, for the reason `POST /devices/{id}/revoke`
// gives.
type DevicePatchRequest struct {
	// The new name for this install in the person's own device list. Absent leaves the
	// stored name unchanged. A revocation list is unusable if the rows do not say which
	// phone they are, so an empty name is refused, as at enrollment.
	//
	// NOT LENGTH-BOUNDED HERE, on the same reasoning `EnrollRequest.device_name` records:
	// the bound is `MaxDeviceNameBytes`, the same server policy enrollment applies, and
	// not a protocol invariant every generated decoder should enforce forever.
	Name *string `json:"name,omitempty"`
	// What kind of install this is, as the install reported it on its last launch.
	// Self-reported and display-only: nothing authorizes on it. Absent leaves the stored
	// value unchanged; a PATCH never clears it. The values are those of `Device.kind`; a
	// plain string with a pattern here rather than that enum, because a client-authored
	// type cannot share an enum with a server-emitted one.
	Kind *string `json:"kind,omitempty"`
	// A short label the install gave for itself on its last launch, such as `FIREFOX ·
	// LINUX` or `CATENARY 0.9`, for the person's own device list. Self-reported,
	// display-only and length-bounded by server policy (`MaxDeviceClientBytes`, not a
	// protocol invariant). Absent leaves the stored value unchanged; a PATCH never clears
	// it.
	Client *string `json:"client,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a DevicePatchRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *DevicePatchRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "DevicePatchRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *DevicePatchRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Name   *string `json:"name"`
		Kind   *string `json:"kind"`
		Client *string `json:"client"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out DevicePatchRequest
	if s.Name != nil {
		out.Name = s.Name
	}
	if s.Kind != nil {
		out.Kind = s.Kind
	}
	if s.Client != nil {
		out.Client = s.Client
	}
	if out.Kind != nil {
		if !regexp.MustCompile(`^(web|android|desktop)$`).MatchString(*out.Kind) {
			return badf(p+".kind", "kind must match %s, got %q", `^(web|android|desktop)$`, *out.Kind)
		}
	}
	*v = out
	return nil
}

// `POST /devices/revoke-others` — sign out everywhere else. The calling device is
// identified by its credential, never by the request, so a body is neither needed nor
// read. The count is informational: a client renders its device list from a fresh `GET
// /devices`, never from this number, because a device may have enrolled or been
// revoked between the call and the read.
type DeviceRevokeOthersResponse struct {
	// How many of the caller's devices this call revoked: every live device except the one
	// whose credential made the call. 0 means there was nothing to revoke, which is an
	// ordinary answer and the answer to a repeat of the same call.
	Revoked int64 `json:"revoked"`
}

// UnmarshalJSON decodes and VALIDATES a DeviceRevokeOthersResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *DeviceRevokeOthersResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "DeviceRevokeOthersResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *DeviceRevokeOthersResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Revoked *int64 `json:"revoked"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out DeviceRevokeOthersResponse
	if s.Revoked == nil {
		return badf(p+".revoked", "required field is missing")
	}
	out.Revoked = *s.Revoked
	if out.Revoked < 0 {
		return badf(p+".revoked", "revoked must be >= 0, got %v", out.Revoked)
	}
	if out.Revoked > 9007199254740991 {
		return badf(p+".revoked", "revoked must be <= 9007199254740991, got %v", out.Revoked)
	}
	*v = out
	return nil
}

// PUT /conversations/{id}/mute (CANT-53). Sets whether the CALLER is notified about
// this conversation: a muted member is not sent a push wake, and reads
// Conversation.muted on every device from its next /sync. It changes nothing for any
// other member, and nothing about what they are sent or may read.
type ConversationMuteRequest struct {
	Muted bool `json:"muted"`
}

// UnmarshalJSON decodes and VALIDATES a ConversationMuteRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *ConversationMuteRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "ConversationMuteRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *ConversationMuteRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Muted *bool `json:"muted"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out ConversationMuteRequest
	if s.Muted == nil {
		return badf(p+".muted", "required field is missing")
	}
	out.Muted = *s.Muted
	*v = out
	return nil
}

// `PUT /push-token` — the calling device registers, or replaces, the token a wake is
// sent to. The device is identified by its credential, never by the request, so one
// device cannot set another's. Sent on every launch and whenever the platform rotates
// the token; repeating it is harmless. `DELETE /push-token` takes no body and removes
// the calling device's registration. A revoked device is sent no wakes whatever it
// registered.
type PushTokenRequest struct {
	// The push registration token this install's platform gave it (an FCM registration
	// token on Android). An opaque string that routes a wake to one install; it is not a
	// credential to this service and authorizes nothing here. Length-bounded by server
	// policy (`MaxPushTokenBytes`, not a protocol invariant).
	Token string `json:"token"`
}

// UnmarshalJSON decodes and VALIDATES a PushTokenRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *PushTokenRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "PushTokenRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *PushTokenRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Token *string `json:"token"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out PushTokenRequest
	if s.Token == nil {
		return badf(p+".token", "required field is missing")
	}
	out.Token = *s.Token
	if !regexp.MustCompile(`^\S+$`).MatchString(out.Token) {
		return badf(p+".token", "token must match %s, got %q", `^\S+$`, out.Token)
	}
	*v = out
	return nil
}

// `POST /conversations/{id}/messages` — the write path for a caller with no socket: a
// bot, an agent, a cron job. A THIN BODY OVER ClientSend AND DELIBERATELY NOT
// ClientSend ITSELF: `type` is a frame-union discriminator this request does not need,
// and `conversation_id` would duplicate the path — a body naming its own conversation
// id could disagree with the one it POSTed to, the same shape RefreshRequest already
// avoids by identifying the device through its token rather than a field beside it
// that could disagree with it. The path is the only source here, so there is nothing
// to disagree with. Same fields otherwise, the identical store insert, the identical
// Message back — CANT-75: the transport is the only thing that differs.
type MessageSendRequest struct {
	// The idempotency key, generated by the caller once per logical message and REUSED
	// verbatim on every retry — the same rule as ClientSend.client_id. The server
	// deduplicates on (account, client_id) and answers a duplicate with the original
	// Message, so a retry after an ambiguous failure is free and safe. A cron-driven bot
	// needs this MORE than a phone does: it retries mechanically, on a timer, possibly
	// from two replicas, and a client that mints a fresh key on retry has re-implemented
	// double-sending.
	ClientID    Uuid                 `json:"client_id"`
	Text        *string              `json:"text,omitempty"`
	Attachments []OutboundAttachment `json:"attachments,omitempty"`
	// Just the id — the server builds the whole ReplyRef from the live source message, the
	// same rule ClientSend.reply_to_message_id states.
	ReplyToMessageID *Uuid `json:"reply_to_message_id,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a MessageSendRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *MessageSendRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "MessageSendRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *MessageSendRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ClientID         *Uuid              `json:"client_id"`
		Text             *string            `json:"text"`
		Attachments      *[]json.RawMessage `json:"attachments"`
		ReplyToMessageID *Uuid              `json:"reply_to_message_id"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out MessageSendRequest
	if s.ClientID == nil {
		return badf(p+".client_id", "required field is missing")
	}
	out.ClientID = *s.ClientID
	if s.Text != nil {
		out.Text = s.Text
	}
	if s.Attachments != nil {
		out.Attachments = make([]OutboundAttachment, len(*s.Attachments))
		for i, raw := range *s.Attachments {
			if err := out.Attachments[i].decode(raw, fmt.Sprintf("%s[%d]", p+".attachments", i), side); err != nil {
				return err
			}
		}
	}
	if s.ReplyToMessageID != nil {
		out.ReplyToMessageID = s.ReplyToMessageID
	}
	if err := checkUuid(out.ClientID, p+".client_id"); err != nil {
		return err
	}
	if out.ReplyToMessageID != nil {
		if err := checkUuid(*out.ReplyToMessageID, p+".reply_to_message_id"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// `POST /conversations/direct` — find-or-create the direct conversation with a handle,
// so a bot can message someone it has never spoken to without already knowing a
// conversation id. Returns the same Conversation either way (CANT-75); the caller
// cannot tell from the response alone whether this call created it.
type DirectConversationRequest struct {
	// The other member's handle. Find-or-create: an existing direct conversation between
	// the caller and this handle is returned unchanged, and a pair that has never spoken
	// gets one conversations row and two conversation_members rows, atomically, so two
	// concurrent requests for the same pair cannot create two conversations.
	Handle string `json:"handle"`
}

// UnmarshalJSON decodes and VALIDATES a DirectConversationRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *DirectConversationRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "DirectConversationRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *DirectConversationRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Handle *string `json:"handle"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out DirectConversationRequest
	if s.Handle == nil {
		return badf(p+".handle", "required field is missing")
	}
	out.Handle = *s.Handle
	if utf8.RuneCountInString(out.Handle) < 1 {
		return badf(p+".handle", "handle must be at least 1 characters, got %d", utf8.RuneCountInString(out.Handle))
	}
	*v = out
	return nil
}

// One person the caller may start a conversation with. Listed by `GET /users`, which
// returns active persons other than the caller; a bot and a deactivated account are
// never listed.
type RosterEntry struct {
	// The person's id; the same id their `User` record carries on `/sync`.
	ID Uuid `json:"id"`
	// Display name as of this response.
	Name string `json:"name"`
	// Two letters for the avatar tile, derived on the server by the same rule as
	// `User.initials`.
	Initials *string `json:"initials,omitempty"`
	// The handle `POST /conversations/direct` and `POST /conversations` take to name this
	// person. Every signed-in person can read every listed handle; that is deliberate
	// (CANT-253 ruling 1) and is why this type exists apart from `User`, which carries
	// none.
	Handle string `json:"handle"`
}

// UnmarshalJSON decodes and VALIDATES a RosterEntry: required fields must be
// present, and every constrained value is checked against the schema.
func (v *RosterEntry) UnmarshalJSON(b []byte) error {
	return v.decode(b, "RosterEntry", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *RosterEntry) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		ID       *Uuid   `json:"id"`
		Name     *string `json:"name"`
		Initials *string `json:"initials"`
		Handle   *string `json:"handle"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out RosterEntry
	if s.ID == nil {
		return badf(p+".id", "required field is missing")
	}
	out.ID = *s.ID
	if s.Name == nil {
		return badf(p+".name", "required field is missing")
	}
	out.Name = *s.Name
	if s.Initials != nil {
		out.Initials = s.Initials
	}
	if s.Handle == nil {
		return badf(p+".handle", "required field is missing")
	}
	out.Handle = *s.Handle
	if err := checkUuid(out.ID, p+".id"); err != nil {
		return err
	}
	if utf8.RuneCountInString(out.Name) < 1 {
		return badf(p+".name", "name must be at least 1 characters, got %d", utf8.RuneCountInString(out.Name))
	}
	if out.Initials != nil {
		if utf8.RuneCountInString(*out.Initials) < 1 {
			return badf(p+".initials", "initials must be at least 1 characters, got %d", utf8.RuneCountInString(*out.Initials))
		}
		if utf8.RuneCountInString(*out.Initials) > 2 {
			return badf(p+".initials", "initials must be at most 2 characters, got %d", utf8.RuneCountInString(*out.Initials))
		}
	}
	if utf8.RuneCountInString(out.Handle) < 1 {
		return badf(p+".handle", "handle must be at least 1 characters, got %d", utf8.RuneCountInString(out.Handle))
	}
	*v = out
	return nil
}

// `GET /users`: every active person other than the caller, ordered by display name and
// then id. Unpaged: its size is bounded by the number of accounts, which is a small
// trusted group.
type RosterResponse struct {
	Users []RosterEntry `json:"users"`
}

// UnmarshalJSON decodes and VALIDATES a RosterResponse: required fields must be
// present, and every constrained value is checked against the schema.
func (v *RosterResponse) UnmarshalJSON(b []byte) error {
	return v.decode(b, "RosterResponse", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *RosterResponse) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Users *[]json.RawMessage `json:"users"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out RosterResponse
	if s.Users == nil {
		return badf(p+".users", "required field is missing")
	}
	out.Users = make([]RosterEntry, len(*s.Users))
	for i, raw := range *s.Users {
		if err := out.Users[i].decode(raw, fmt.Sprintf("%s[%d]", p+".users", i), side); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// `POST /conversations`: create a group conversation containing the caller and the
// named members, atomically, and return the `Conversation` as the caller would see it
// on `/sync` (201). Membership is fixed at creation; nothing adds or removes a member
// afterwards. The caller is a member without being listed.
type CreateGroupRequest struct {
	// The room's name: 1 to 80 characters after trimming surrounding whitespace. Not
	// unique; two rooms may share a name.
	Name string `json:"name"`
	// The handles of the other members: 1 to 49 entries, no duplicates, none the caller's
	// own and none a bot. A handle that names nobody or a deactivated account refuses the
	// whole request with `conversation_not_found` and creates nothing; any other violation
	// is a 400.
	MemberHandles []string `json:"member_handles"`
	// Optional. A client-minted id for this create. A replay of the same `request_id` by
	// the same caller returns the room the first request made (200) instead of making a
	// second.
	RequestID *Uuid `json:"request_id,omitempty"`
}

// UnmarshalJSON decodes and VALIDATES a CreateGroupRequest: required fields must be
// present, and every constrained value is checked against the schema.
func (v *CreateGroupRequest) UnmarshalJSON(b []byte) error {
	return v.decode(b, "CreateGroupRequest", sideServer)
}

// decode carries the JSON path, so a nested failure names the field it came
// from rather than the outermost type, and the decode side (CANT-177).
func (v *CreateGroupRequest) decode(b []byte, p string, side decodeSide) error {
	var s struct {
		Name          *string   `json:"name"`
		MemberHandles *[]string `json:"member_handles"`
		RequestID     *Uuid     `json:"request_id"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return decodeErr(p, err)
	}
	var out CreateGroupRequest
	if s.Name == nil {
		return badf(p+".name", "required field is missing")
	}
	out.Name = *s.Name
	if s.MemberHandles == nil {
		return badf(p+".member_handles", "required field is missing")
	}
	out.MemberHandles = *s.MemberHandles
	if s.RequestID != nil {
		out.RequestID = s.RequestID
	}
	if utf8.RuneCountInString(out.Name) < 1 {
		return badf(p+".name", "name must be at least 1 characters, got %d", utf8.RuneCountInString(out.Name))
	}
	if utf8.RuneCountInString(out.Name) > 80 {
		return badf(p+".name", "name must be at most 80 characters, got %d", utf8.RuneCountInString(out.Name))
	}
	if len(out.MemberHandles) < 1 {
		return badf(p+".member_handles", "must have at least 1 items, got %d", len(out.MemberHandles))
	}
	if len(out.MemberHandles) > 49 {
		return badf(p+".member_handles", "must have at most 49 items, got %d", len(out.MemberHandles))
	}
	for i0, v0 := range out.MemberHandles {
		_ = i0
		if utf8.RuneCountInString(v0) < 1 {
			return badf(fmt.Sprintf("%s[%d]", p+".member_handles", i0), "member_handles must be at least 1 characters, got %d", utf8.RuneCountInString(v0))
		}
	}
	if out.RequestID != nil {
		if err := checkUuid(*out.RequestID, p+".request_id"); err != nil {
			return err
		}
	}
	*v = out
	return nil
}

// DecodeAttachment dispatches on "kind". A nil result with a nil error
// means an unrecognised tag, which callers MUST treat as "ignore and carry on".
func DecodeAttachment(b []byte) (Attachment, error) {
	return decodeAttachment(b, "Attachment", sideServer)
}

// decodeAttachment is DecodeAttachment with the caller's JSON path, so a failure
// names the field the frame arrived in rather than the union type, and with
// the decode side (CANT-177).
func decodeAttachment(b []byte, p string, side decodeSide) (Attachment, error) {
	var probe struct {
		T string `json:"kind"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, decodeErr(p, err)
	}
	switch probe.T {
	case "voice":
		var v VoiceAttachment
		if err := v.decode(b, p+"[voice]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "image":
		var v ImageAttachment
		if err := v.decode(b, p+"[image]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "link":
		var v LinkAttachment
		if err := v.decode(b, p+"[link]", side); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, nil
}

// DecodeClientFrame dispatches on "type". A nil result with a nil error
// means an unrecognised tag, which callers MUST treat as "ignore and carry on".
func DecodeClientFrame(b []byte) (ClientFrame, error) {
	return decodeClientFrame(b, "ClientFrame", sideServer)
}

// decodeClientFrame is DecodeClientFrame with the caller's JSON path, so a failure
// names the field the frame arrived in rather than the union type, and with
// the decode side (CANT-177).
func decodeClientFrame(b []byte, p string, side decodeSide) (ClientFrame, error) {
	var probe struct {
		T string `json:"type"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, decodeErr(p, err)
	}
	switch probe.T {
	case "hello":
		var v ClientHello
		if err := v.decode(b, p+"[hello]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ping":
		var v Ping
		if err := v.decode(b, p+"[ping]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "pong":
		var v Pong
		if err := v.decode(b, p+"[pong]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "send":
		var v ClientSend
		if err := v.decode(b, p+"[send]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "read":
		var v ClientRead
		if err := v.decode(b, p+"[read]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "typing":
		var v ClientTyping
		if err := v.decode(b, p+"[typing]", side); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, nil
}

// DecodeServerFrame dispatches on "type". A nil result with a nil error
// means an unrecognised tag, which callers MUST treat as "ignore and carry on".
func DecodeServerFrame(b []byte) (ServerFrame, error) {
	return decodeServerFrame(b, "ServerFrame", sideServer)
}

// DecodeServerFrameAsClient is DecodeServerFrame for Go code acting as a CLIENT
// (CANT-177): a client-open enum value this schema version does not define
// decodes to the sentinel "unknown" and is reported once, exactly as in
// TypeScript and Dart. Every other constraint is enforced as on the server.
// Server code must not call it; a guard in internal/wire holds that.
func DecodeServerFrameAsClient(b []byte) (ServerFrame, error) {
	return decodeServerFrame(b, "ServerFrame", sideClient)
}

// decodeServerFrame is DecodeServerFrame with the caller's JSON path, so a failure
// names the field the frame arrived in rather than the union type, and with
// the decode side (CANT-177).
func decodeServerFrame(b []byte, p string, side decodeSide) (ServerFrame, error) {
	var probe struct {
		T string `json:"type"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, decodeErr(p, err)
	}
	switch probe.T {
	case "ready":
		var v ServerReady
		if err := v.decode(b, p+"[ready]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ping":
		var v Ping
		if err := v.decode(b, p+"[ping]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "pong":
		var v Pong
		if err := v.decode(b, p+"[pong]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ack":
		var v ServerAck
		if err := v.decode(b, p+"[ack]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "conversation":
		var v ServerConversationFrame
		if err := v.decode(b, p+"[conversation]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "user":
		var v ServerUserFrame
		if err := v.decode(b, p+"[user]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "message":
		var v ServerMessageFrame
		if err := v.decode(b, p+"[message]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "receipt":
		var v ServerReceipt
		if err := v.decode(b, p+"[receipt]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "typing":
		var v ServerTyping
		if err := v.decode(b, p+"[typing]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "error":
		var v ServerError
		if err := v.decode(b, p+"[error]", side); err != nil {
			return nil, err
		}
		return v, nil
	case "resync_required":
		var v ServerResyncRequired
		if err := v.decode(b, p+"[resync_required]", side); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, nil
}

// DecodeNamed decodes a named wire type. Unions return a nil value with a nil
// error for an unrecognised tag.
func DecodeNamed(name string, b []byte) (any, error) {
	return decodeNamed(name, b, sideServer)
}

// DecodeNamedAsClient is DecodeNamed for Go code acting as a CLIENT (CANT-177):
// a client-open enum value this schema version does not define decodes to the
// sentinel "unknown" and is reported once, exactly as in TypeScript and Dart.
// Every other constraint is enforced as on the server. Server code must not
// call it; a guard in internal/wire holds that.
func DecodeNamedAsClient(name string, b []byte) (any, error) {
	return decodeNamed(name, b, sideClient)
}

func decodeNamed(name string, b []byte, side decodeSide) (any, error) {
	switch name {
	case "User":
		var v User
		if err := v.decode(b, "User", side); err != nil {
			return nil, err
		}
		return v, nil
	case "TranscriptSegment":
		var v TranscriptSegment
		if err := v.decode(b, "TranscriptSegment", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Transcript":
		var v Transcript
		if err := v.decode(b, "Transcript", side); err != nil {
			return nil, err
		}
		return v, nil
	case "VoiceAttachment":
		var v VoiceAttachment
		if err := v.decode(b, "VoiceAttachment", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ImageAttachment":
		var v ImageAttachment
		if err := v.decode(b, "ImageAttachment", side); err != nil {
			return nil, err
		}
		return v, nil
	case "LinkAttachment":
		var v LinkAttachment
		if err := v.decode(b, "LinkAttachment", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Attachment":
		v, err := decodeAttachment(b, "Attachment", side)
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, nil
		}
		return v, nil
	case "ReplyRef":
		var v ReplyRef
		if err := v.decode(b, "ReplyRef", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Message":
		var v Message
		if err := v.decode(b, "Message", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Conversation":
		var v Conversation
		if err := v.decode(b, "Conversation", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ClientHello":
		var v ClientHello
		if err := v.decode(b, "ClientHello", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerReady":
		var v ServerReady
		if err := v.decode(b, "ServerReady", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Ping":
		var v Ping
		if err := v.decode(b, "Ping", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Pong":
		var v Pong
		if err := v.decode(b, "Pong", side); err != nil {
			return nil, err
		}
		return v, nil
	case "OutboundAttachment":
		var v OutboundAttachment
		if err := v.decode(b, "OutboundAttachment", side); err != nil {
			return nil, err
		}
		return v, nil
	case "LinkPreviewRequest":
		var v LinkPreviewRequest
		if err := v.decode(b, "LinkPreviewRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "LinkPreviewResponse":
		var v LinkPreviewResponse
		if err := v.decode(b, "LinkPreviewResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ClientSend":
		var v ClientSend
		if err := v.decode(b, "ClientSend", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerAck":
		var v ServerAck
		if err := v.decode(b, "ServerAck", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerConversationFrame":
		var v ServerConversationFrame
		if err := v.decode(b, "ServerConversationFrame", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerUserFrame":
		var v ServerUserFrame
		if err := v.decode(b, "ServerUserFrame", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerMessageFrame":
		var v ServerMessageFrame
		if err := v.decode(b, "ServerMessageFrame", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerReceipt":
		var v ServerReceipt
		if err := v.decode(b, "ServerReceipt", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ClientRead":
		var v ClientRead
		if err := v.decode(b, "ClientRead", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ClientTyping":
		var v ClientTyping
		if err := v.decode(b, "ClientTyping", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerTyping":
		var v ServerTyping
		if err := v.decode(b, "ServerTyping", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerError":
		var v ServerError
		if err := v.decode(b, "ServerError", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ServerResyncRequired":
		var v ServerResyncRequired
		if err := v.decode(b, "ServerResyncRequired", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ClientFrame":
		v, err := decodeClientFrame(b, "ClientFrame", side)
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, nil
		}
		return v, nil
	case "ServerFrame":
		v, err := decodeServerFrame(b, "ServerFrame", side)
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, nil
		}
		return v, nil
	case "SyncResponse":
		var v SyncResponse
		if err := v.decode(b, "SyncResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "EnrollRequest":
		var v EnrollRequest
		if err := v.decode(b, "EnrollRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "EnrollResponse":
		var v EnrollResponse
		if err := v.decode(b, "EnrollResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "RefreshRequest":
		var v RefreshRequest
		if err := v.decode(b, "RefreshRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "RefreshResponse":
		var v RefreshResponse
		if err := v.decode(b, "RefreshResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "Device":
		var v Device
		if err := v.decode(b, "Device", side); err != nil {
			return nil, err
		}
		return v, nil
	case "DeviceListResponse":
		var v DeviceListResponse
		if err := v.decode(b, "DeviceListResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "DeviceEnrollmentResponse":
		var v DeviceEnrollmentResponse
		if err := v.decode(b, "DeviceEnrollmentResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "DevicePatchRequest":
		var v DevicePatchRequest
		if err := v.decode(b, "DevicePatchRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "DeviceRevokeOthersResponse":
		var v DeviceRevokeOthersResponse
		if err := v.decode(b, "DeviceRevokeOthersResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "ConversationMuteRequest":
		var v ConversationMuteRequest
		if err := v.decode(b, "ConversationMuteRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "PushTokenRequest":
		var v PushTokenRequest
		if err := v.decode(b, "PushTokenRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "MessageSendRequest":
		var v MessageSendRequest
		if err := v.decode(b, "MessageSendRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "DirectConversationRequest":
		var v DirectConversationRequest
		if err := v.decode(b, "DirectConversationRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	case "RosterEntry":
		var v RosterEntry
		if err := v.decode(b, "RosterEntry", side); err != nil {
			return nil, err
		}
		return v, nil
	case "RosterResponse":
		var v RosterResponse
		if err := v.decode(b, "RosterResponse", side); err != nil {
			return nil, err
		}
		return v, nil
	case "CreateGroupRequest":
		var v CreateGroupRequest
		if err := v.decode(b, "CreateGroupRequest", side); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, fmt.Errorf("wire: unknown type %q", name)
}
