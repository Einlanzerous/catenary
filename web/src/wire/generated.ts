// Code generated from schema/catenary.wire.v1.schema.json. DO NOT EDIT.
//
// Regenerate with `npm run gen` from web/. Wire version 1.
// Editing this file by hand makes it a hand-written file with extra steps,
// and `npm run gen:check` will fail in CI the moment you do.
// See IDEA-27 (R4).

/* eslint-disable */

export const WIRE_VERSION = 1

// Thrown when a frame does not match the schema. Carries the JSON path so a malformed
// field is identifiable from a log line rather than requiring a repro.
export class WireFormatError extends Error {
  constructor(public readonly path: string, message: string) {
    super(`${path}: ${message}`)
    this.name = 'WireFormatError'
  }
}

const bad = (p: string, m: string): never => { throw new WireFormatError(p, m) }
const asStr = (v: unknown, p: string): string => typeof v === 'string' ? v : bad(p, `expected string, got ${typeof v}`)
const asBool = (v: unknown, p: string): boolean => typeof v === 'boolean' ? v : bad(p, `expected boolean, got ${typeof v}`)
const asNum = (v: unknown, p: string): number => typeof v === 'number' && Number.isFinite(v) ? v : bad(p, `expected number, got ${typeof v}`)
const asInt = (v: unknown, p: string): number => {
  const n = asNum(v, p)
  if (!Number.isInteger(n)) bad(p, `expected integer, got ${n}`)
  // The schema caps every ordinal at 2^53-1 precisely so this cannot bite.
  if (!Number.isSafeInteger(n)) bad(p, `integer ${n} exceeds the safe range and has already lost precision`)
  return n
}
const asArray = (v: unknown, p: string, min?: number, max?: number): unknown[] => {
  if (!Array.isArray(v)) return bad(p, `expected array, got ${typeof v}`)
  if (min !== undefined && v.length < min) bad(p, `must have at least ${min} items, got ${v.length}`)
  if (max !== undefined && v.length > max) bad(p, `must have at most ${max} items, got ${v.length}`)
  return v
}
const asObj = (v: unknown, p: string): Record<string, unknown> => (typeof v === 'object' && v !== null && !Array.isArray(v)) ? v as Record<string, unknown> : bad(p, `expected object, got ${v === null ? 'null' : typeof v}`)
const asOneOf = <T extends string>(v: unknown, allowed: readonly T[], p: string): T => {
  const s = asStr(v, p)
  return (allowed as readonly string[]).includes(s) ? s as T : bad(p, `expected one of ${allowed.join('|')}, got ${JSON.stringify(s)}`)
}

/* CANT-74: an enum a client can RECEIVE is open on the clients. A value this schema
 * version does not know decodes to the sentinel "unknown" and is reported ONCE per
 * (enum, raw) per process — a busy thread would otherwise print it hundreds of times. */
let serverWireVersion: number | undefined
/** Call on `ready` so the report can say how far apart the two ends are. */
export function setServerWireVersion(v: number | undefined): void { serverWireVersion = v }
let onUnknownWireValue: (message: string) => void = (m) => console.warn(m)
/** Where the report goes. Defaults to console.warn; an app or a test may replace it. */
export function setOnUnknownWireValue(fn: (message: string) => void): void { onUnknownWireValue = fn }
const warned = new Set<string>()
function warnUnknown(enumName: string, raw: string): void {
  const key = `${enumName}\u0000${raw}`
  if (warned.has(key)) return
  warned.add(key)
  const server = serverWireVersion === undefined ? '' : `, server wire_version ${serverWireVersion}`
  onUnknownWireValue(`wire: ${enumName}: unknown value ${JSON.stringify(raw)} decoded as unknown (client wire_version ${WIRE_VERSION}${server})`)
}
/** Exhaustiveness. `default: assertNever(v)` makes the compiler demand an arm for every
 *  member of a client-open enum, the sentinel included. */
export function assertNever(v: never): never { throw new Error(`unreachable: ${JSON.stringify(v)}`) }

/** Drops undefined so an absent optional is omitted rather than emitted as null. */
const compact = <T extends Record<string, unknown>>(o: T): T => {
  for (const k of Object.keys(o)) if (o[k] === undefined) delete o[k]
  return o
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
export type Seq = number
const asSeq = (v: unknown, p: string): Seq => {
  const x = asInt(v, p)
  if (x < 1) bad(p, `Seq must be >= 1, got ${x}`)
  if (x > 9007199254740991) bad(p, `Seq must be <= 9007199254740991, got ${x}`)
  return x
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
export type LogSeq = number
const asLogSeq = (v: unknown, p: string): LogSeq => {
  const x = asInt(v, p)
  if (x < 0) bad(p, `LogSeq must be >= 0, got ${x}`)
  if (x > 9007199254740991) bad(p, `LogSeq must be <= 9007199254740991, got ${x}`)
  return x
}

// Lowercase hyphenated UUID. Lowercase is normative: these are compared as strings in
// caches and idempotency keys, and a client that sends uppercase would defeat
// deduplication.
export type Uuid = string
const UuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const asUuid = (v: unknown, p: string): Uuid => {
  const x = asStr(v, p)
  if (!UuidPattern.test(x)) bad(p, `Uuid must match ^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$, got ${JSON.stringify(x)}`)
  return x
}

// RFC 3339, UTC, exactly three fractional digits, literal Z. The pattern is enforced
// rather than advisory because `2026-08-17T04:22:01Z` and
// `2026-08-17T04:22:01.193000Z` both parse fine in all three languages and then sort
// differently as strings.
export type Timestamp = string
const TimestampPattern = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$/
const asTimestamp = (v: unknown, p: string): Timestamp => {
  const x = asStr(v, p)
  if (!TimestampPattern.test(x)) bad(p, `Timestamp must match ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$, got ${JSON.stringify(x)}`)
  return x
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
export type Token = string
const TokenPattern = /^[A-Za-z0-9_-]{43}$/
const asToken = (v: unknown, p: string): Token => {
  const x = asStr(v, p)
  if (!TokenPattern.test(x)) bad(p, `Token must match ^[A-Za-z0-9_-]{43}$, got ${JSON.stringify(x)}`)
  return x
}

// D4: everything is a conversation. `direct` is two members, `group` is any number,
// and `self` is exactly one: the person it belongs to. None of them is a distinct
// entity. Adding a third member to a direct conversation promotes it to `group` and is
// a row insert plus this field changing, never a migration. A `self` conversation
// never gains a member and is never promoted: nothing in the server adds one. THIS
// ENUM STAYS CLIENT-OPEN (`x-catenary-client-open: true`): a client that does not know
// a value decodes it to the `unknown` sentinel and renders it as `group`, which is how
// a build that predates `self` draws one, and `x-wire-version` stays 1 (CANT-74).
// CLIENT-OPEN (CANT-74): reachable from server root SyncResponse via SyncResponse >
// Conversation > ConversationKind. A value this schema version does not know decodes
// to the sentinel `unknown` and is reported once; the server refuses it. Every switch
// over this type needs an arm for `unknown`.
export type ConversationKind = "direct" | "group" | "self" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const ConversationKindValues = ["direct", "group", "self"] as const
const asConversationKind = (v: unknown, p: string): ConversationKind => {
  const s = asStr(v, p)
  if ((ConversationKindValues as readonly string[]).includes(s)) return s as ConversationKind
  warnUnknown("ConversationKind", s)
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
// CLIENT-OPEN (CANT-74): reachable from server root SyncResponse via SyncResponse >
// User > UserKind. A value this schema version does not know decodes to the sentinel
// `unknown` and is reported once; the server refuses it. Every switch over this type
// needs an arm for `unknown`.
export type UserKind = "person" | "bot" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const UserKindValues = ["person", "bot"] as const
const asUserKind = (v: unknown, p: string): UserKind => {
  const s = asStr(v, p)
  if ((UserKindValues as readonly string[]).includes(s)) return s as UserKind
  warnUnknown("UserKind", s)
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
// CLIENT-OPEN (CANT-74): reachable from server root SyncResponse via SyncResponse >
// Message > DeliveryState. A value this schema version does not know decodes to the
// sentinel `unknown` and is reported once; the server refuses it. Every switch over
// this type needs an arm for `unknown`.
export type DeliveryState = "sent" | "delivered" | "read" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const DeliveryStateValues = ["sent", "delivered", "read"] as const
const asDeliveryState = (v: unknown, p: string): DeliveryState => {
  const s = asStr(v, p)
  if ((DeliveryStateValues as readonly string[]).includes(s)) return s as DeliveryState
  warnUnknown("DeliveryState", s)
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
// CLIENT-OPEN (CANT-74): reachable from server root SyncResponse via SyncResponse >
// Message > Attachment > VoiceAttachment > Transcript > TranscriptState. A value this
// schema version does not know decodes to the sentinel `unknown` and is reported once;
// the server refuses it. Every switch over this type needs an arm for `unknown`.
export type TranscriptState = "pending" | "ready" | "failed" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const TranscriptStateValues = ["pending", "ready", "failed"] as const
const asTranscriptState = (v: unknown, p: string): TranscriptState => {
  const s = asStr(v, p)
  if ((TranscriptStateValues as readonly string[]).includes(s)) return s as TranscriptState
  warnUnknown("TranscriptState", s)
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
export type DurationMs = number
const asDurationMs = (v: unknown, p: string): DurationMs => {
  const x = asInt(v, p)
  if (x < 0) bad(p, `DurationMs must be >= 0, got ${x}`)
  if (x > 9007199254740991) bad(p, `DurationMs must be <= 9007199254740991, got ${x}`)
  return x
}

// The four source types the canvas's replies section renders.
// CLIENT-OPEN (CANT-74): reachable from server root SyncResponse via SyncResponse >
// Message > ReplyRef > ReplyRefKind. A value this schema version does not know decodes
// to the sentinel `unknown` and is reported once; the server refuses it. Every switch
// over this type needs an arm for `unknown`.
export type ReplyRefKind = "text" | "voice" | "image" | "link" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const ReplyRefKindValues = ["text", "voice", "image", "link"] as const
const asReplyRefKind = (v: unknown, p: string): ReplyRefKind => {
  const s = asStr(v, p)
  if ((ReplyRefKindValues as readonly string[]).includes(s)) return s as ReplyRefKind
  warnUnknown("ReplyRefKind", s)
  return "unknown"
}

// CLOSED EVERYWHERE (CANT-74): reachable only from client root ClientFrame via
// ClientFrame > ClientTyping > TypingState. A client authors it and never decodes a
// value newer than itself, so an unrecognised value is refused on every side.
export type TypingState = "start" | "stop"
export const TypingStateValues = ["start", "stop"] as const
const asTypingState = (v: unknown, p: string): TypingState => asOneOf(v, TypingStateValues, p)

// CLIENT-OPEN (CANT-74): reachable from server root ServerFrame via ServerFrame >
// ServerError > ErrorCode. A value this schema version does not know decodes to the
// sentinel `unknown` and is reported once; the server refuses it. Every switch over
// this type needs an arm for `unknown`.
export type ErrorCode = "unauthorized" | "wire_version_unsupported" | "rate_limited" | "not_a_member" | "conversation_not_found" | "message_too_large" | "upload_not_found" | "internal" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const ErrorCodeValues = ["unauthorized", "wire_version_unsupported", "rate_limited", "not_a_member", "conversation_not_found", "message_too_large", "upload_not_found", "internal"] as const
const asErrorCode = (v: unknown, p: string): ErrorCode => {
  const s = asStr(v, p)
  if ((ErrorCodeValues as readonly string[]).includes(s)) return s as ErrorCode
  warnUnknown("ErrorCode", s)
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
// CLIENT-OPEN (CANT-74): reachable from server root ServerFrame via ServerFrame >
// ServerResyncRequired > ResyncReason. A value this schema version does not know
// decodes to the sentinel `unknown` and is reported once; the server refuses it. Every
// switch over this type needs an arm for `unknown`.
export type ResyncReason = "cursor_too_old" | "membership_changed" | "retention_purge" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const ResyncReasonValues = ["cursor_too_old", "membership_changed", "retention_purge"] as const
const asResyncReason = (v: unknown, p: string): ResyncReason => {
  const s = asStr(v, p)
  if ((ResyncReasonValues as readonly string[]).includes(s)) return s as ResyncReason
  warnUnknown("ResyncReason", s)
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
// CLIENT-OPEN (CANT-74): reachable from server root DeviceListResponse via
// DeviceListResponse > Device > DeviceKind. A value this schema version does not know
// decodes to the sentinel `unknown` and is reported once; the server refuses it. Every
// switch over this type needs an arm for `unknown`.
export type DeviceKind = "web" | "android" | "desktop" | "unknown"
/** The wire set — the values this schema version defines. Never the sentinel. */
export const DeviceKindValues = ["web", "android", "desktop"] as const
const asDeviceKind = (v: unknown, p: string): DeviceKind => {
  const s = asStr(v, p)
  if ((DeviceKindValues as readonly string[]).includes(s)) return s as DeviceKind
  warnUnknown("DeviceKind", s)
  return "unknown"
}

export interface User {
  id: Uuid
  // Display name. The typing-indicator naming rule uses the first whitespace-separated
  // token of this as the first name.
  name: string
  // Two letters for the avatar tile. Server-derived so web and Flutter cannot disagree
  // about how to abbreviate a name — deriving this client-side is a two-implementation
  // problem for zero benefit.
  initials?: string
  kind?: UserKind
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
  deactivated?: boolean
}

export function decodeUser(v: unknown, p = "User"): User {
  const o = asObj(v, p)
  return {
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : asUuid(o["id"], `${p}.id`),
    name: o["name"] === undefined || o["name"] === null ? bad(`${p}.name`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `name must be at least 1 characters, got ${[...x].length}`); return x })(o["name"], `${p}.name`),
    initials: o["initials"] === undefined || o["initials"] === null ? undefined : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `initials must be at least 1 characters, got ${[...x].length}`); if ([...x].length > 2) bad(p, `initials must be at most 2 characters, got ${[...x].length}`); return x })(o["initials"], `${p}.initials`),
    kind: o["kind"] === undefined || o["kind"] === null ? undefined : asUserKind(o["kind"], `${p}.kind`),
    deactivated: o["deactivated"] === undefined || o["deactivated"] === null ? undefined : asBool(o["deactivated"], `${p}.deactivated`),
  }
}

export function encodeUser(v: User): Record<string, unknown> {
  return compact({
    "id": v.id,
    "name": v.name,
    "initials": v.initials === undefined ? undefined : v.initials,
    "kind": v.kind === undefined ? undefined : v.kind,
    "deactivated": v.deactivated === undefined ? undefined : v.deactivated,
  })
}

// One timed span of transcript, used by search's JUMP TO and by playback highlighting.
export interface TranscriptSegment {
  // Offset from the start of the clip.
  atMs: DurationMs
  text: string
}

export function decodeTranscriptSegment(v: unknown, p = "TranscriptSegment"): TranscriptSegment {
  const o = asObj(v, p)
  return {
    atMs: o["at_ms"] === undefined || o["at_ms"] === null ? bad(`${p}.at_ms`, 'required field is missing') : asDurationMs(o["at_ms"], `${p}.at_ms`),
    text: o["text"] === undefined || o["text"] === null ? bad(`${p}.text`, 'required field is missing') : asStr(o["text"], `${p}.text`),
  }
}

export function encodeTranscriptSegment(v: TranscriptSegment): Record<string, unknown> {
  return compact({
    "at_ms": v.atMs,
    "text": v.text,
  })
}

export interface Transcript {
  state: TranscriptState
  // Present when state is `ready`.
  text?: string
  // Server-computed. The web client currently derives this from the text on screen so
  // the count cannot lie; that stays true — a client SHOULD prefer its own count of the
  // text it is actually rendering and treat this as a hint for collapsed state.
  wordCount?: number
  segments?: TranscriptSegment[]
  // e.g. `whisper.cpp/small.en`. Recorded because a transcript's quality is not
  // interpretable without knowing what produced it, and R3 expects the model to be a
  // tunable knob.
  engine?: string
  // BCP 47.
  language?: string
  // Server's own estimate of remaining work, shown while `pending`. A client must not
  // invent one.
  etaSec?: number
}

export function decodeTranscript(v: unknown, p = "Transcript"): Transcript {
  const o = asObj(v, p)
  return {
    state: o["state"] === undefined || o["state"] === null ? bad(`${p}.state`, 'required field is missing') : asTranscriptState(o["state"], `${p}.state`),
    text: o["text"] === undefined || o["text"] === null ? undefined : asStr(o["text"], `${p}.text`),
    wordCount: o["word_count"] === undefined || o["word_count"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `word_count must be >= 0, got ${x}`); return x })(o["word_count"], `${p}.word_count`),
    segments: o["segments"] === undefined || o["segments"] === null ? undefined : asArray(o["segments"], `${p}.segments`).map((x, i) => decodeTranscriptSegment(x, `${p}.segments[${i}]`)),
    engine: o["engine"] === undefined || o["engine"] === null ? undefined : asStr(o["engine"], `${p}.engine`),
    language: o["language"] === undefined || o["language"] === null ? undefined : asStr(o["language"], `${p}.language`),
    etaSec: o["eta_sec"] === undefined || o["eta_sec"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `eta_sec must be >= 0, got ${x}`); return x })(o["eta_sec"], `${p}.eta_sec`),
  }
}

export function encodeTranscript(v: Transcript): Record<string, unknown> {
  return compact({
    "state": v.state,
    "text": v.text === undefined ? undefined : v.text,
    "word_count": v.wordCount === undefined ? undefined : v.wordCount,
    "segments": v.segments === undefined ? undefined : v.segments.map((x) => encodeTranscriptSegment(x)),
    "engine": v.engine === undefined ? undefined : v.engine,
    "language": v.language === undefined ? undefined : v.language,
    "eta_sec": v.etaSec === undefined ? undefined : v.etaSec,
  })
}

export interface VoiceAttachment {
  readonly kind: "voice"
  // Media URL; stable, not time-limited. This server serves it relative to its own
  // origin under `/media/`. A client may rely on that path prefix only: it may replace
  // `/media/` with `/device-media/` to fetch the same bytes with its access token, and
  // may append `&v=thumb` to an image URL. Everything after the prefix is opaque.
  url: string
  durationMs: DurationMs
  // Amplitude peaks 0–100, computed server-side ONCE and stored with the message.
  // Deliberate call 13 of the design canvas: the bar pattern must be identical in web
  // and Flutter, which is only true if both render the same stored array.
  //
  // This is not a style preference. The canvas's own seeded generator multiplies by
  // 1103515245, which for seeds near 2^31 exceeds 2^53 — so JavaScript rounds where
  // Dart's 64-bit int does not, and the identical seed yields different bars. Any
  // client-side generation reintroduces that. Clients render this array and never
  // synthesise one.
  peaks: number[]
  transcript: Transcript
}

export function decodeVoiceAttachment(v: unknown, p = "VoiceAttachment"): VoiceAttachment {
  const o = asObj(v, p)
  return {
    kind: "voice",
    url: o["url"] === undefined || o["url"] === null ? bad(`${p}.url`, 'required field is missing') : asStr(o["url"], `${p}.url`),
    durationMs: o["duration_ms"] === undefined || o["duration_ms"] === null ? bad(`${p}.duration_ms`, 'required field is missing') : asDurationMs(o["duration_ms"], `${p}.duration_ms`),
    peaks: o["peaks"] === undefined || o["peaks"] === null ? bad(`${p}.peaks`, 'required field is missing') : asArray(o["peaks"], `${p}.peaks`, undefined, 512).map((x, i) => ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `peaks must be >= 0, got ${x}`); if (x > 100) bad(p, `peaks must be <= 100, got ${x}`); return x })(x, `${p}.peaks[${i}]`)),
    transcript: o["transcript"] === undefined || o["transcript"] === null ? bad(`${p}.transcript`, 'required field is missing') : decodeTranscript(o["transcript"], `${p}.transcript`),
  }
}

export function encodeVoiceAttachment(v: VoiceAttachment): Record<string, unknown> {
  return compact({
    "kind": "voice",
    "url": v.url,
    "duration_ms": v.durationMs,
    "peaks": v.peaks.map((x) => x),
    "transcript": encodeTranscript(v.transcript),
  })
}

export interface ImageAttachment {
  readonly kind: "image"
  // Media URL; stable, not time-limited. This server serves it relative to its own
  // origin under `/media/`. A client may rely on that path prefix only: it may replace
  // `/media/` with `/device-media/` to fetch the same bytes with its access token, and
  // may append `&v=thumb` to an image URL. Everything after the prefix is opaque.
  url: string
  filename: string
  // Stored intrinsic width. The client caps the rendered box at 340x400 from this ratio,
  // so the row height is final before a byte of image data arrives — which is the
  // property the blurhash placeholder exists to protect.
  width: number
  height: number
  bytes: number
  // Blurhash. Absent means render the plane flat; never means block on the image.
  placeholder?: string
}

export function decodeImageAttachment(v: unknown, p = "ImageAttachment"): ImageAttachment {
  const o = asObj(v, p)
  return {
    kind: "image",
    url: o["url"] === undefined || o["url"] === null ? bad(`${p}.url`, 'required field is missing') : asStr(o["url"], `${p}.url`),
    filename: o["filename"] === undefined || o["filename"] === null ? bad(`${p}.filename`, 'required field is missing') : asStr(o["filename"], `${p}.filename`),
    width: o["width"] === undefined || o["width"] === null ? bad(`${p}.width`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `width must be >= 1, got ${x}`); return x })(o["width"], `${p}.width`),
    height: o["height"] === undefined || o["height"] === null ? bad(`${p}.height`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `height must be >= 1, got ${x}`); return x })(o["height"], `${p}.height`),
    bytes: o["bytes"] === undefined || o["bytes"] === null ? bad(`${p}.bytes`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `bytes must be >= 0, got ${x}`); return x })(o["bytes"], `${p}.bytes`),
    placeholder: o["placeholder"] === undefined || o["placeholder"] === null ? undefined : asStr(o["placeholder"], `${p}.placeholder`),
  }
}

export function encodeImageAttachment(v: ImageAttachment): Record<string, unknown> {
  return compact({
    "kind": "image",
    "url": v.url,
    "filename": v.filename,
    "width": v.width,
    "height": v.height,
    "bytes": v.bytes,
    "placeholder": v.placeholder === undefined ? undefined : v.placeholder,
  })
}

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
export interface LinkAttachment {
  readonly kind: "link"
  // The URL as the sender typed it, http or https. Its host is what a client shows;
  // nothing else on the card vouches for it.
  url: string
  // The page's own title (og:title, twitter:title or <title>), at most 200 characters.
  // Page-chosen text: render as plain text.
  title?: string
  // The page's own description, at most 300 characters. Page-chosen text: render as
  // plain text.
  description?: string
  // Deprecated (CANT-331): no longer set by the server; cards made before CANT-331 may
  // carry the page's og:site_name. Never the host a client shows: derive that from url.
  siteName?: string
  // A stable signed media URL for the card image, with the same form and client rules as
  // ImageAttachment.url. Absent for a text-only card.
  imageUrl?: string
  // Stored intrinsic width of the card image. Present together with image_height, or not
  // at all.
  imageWidth?: number
  // Stored intrinsic height of the card image. Present together with image_width, or not
  // at all.
  imageHeight?: number
  // Blurhash. Absent means render the plane flat; never means block on the image.
  imagePlaceholder?: string
  // The host the server's fetch finally got the page from, when a redirect took it off
  // the site of url (CANT-331): lowercase ASCII, an IDN as punycode (xn--), an IPv6
  // literal in brackets, no scheme, port, path or query. Absent when nothing redirected,
  // when every hop stayed on url's site (judged by the server against the public suffix
  // list when the card was made, so a www. or go. hop leaves it absent), and on every
  // card made before this field existed. Absent means show url's host alone. A client
  // shows it only as a second host after url's own, normalized the same way, and never
  // instead of it: url is what a tap opens. The target's redirects chose it, so it is
  // bounded to a host by this pattern and is never rendered as a link.
  finalHost?: string
}

export function decodeLinkAttachment(v: unknown, p = "LinkAttachment"): LinkAttachment {
  const o = asObj(v, p)
  return {
    kind: "link",
    url: o["url"] === undefined || o["url"] === null ? bad(`${p}.url`, 'required field is missing') : asStr(o["url"], `${p}.url`),
    title: o["title"] === undefined || o["title"] === null ? undefined : asStr(o["title"], `${p}.title`),
    description: o["description"] === undefined || o["description"] === null ? undefined : asStr(o["description"], `${p}.description`),
    siteName: o["site_name"] === undefined || o["site_name"] === null ? undefined : asStr(o["site_name"], `${p}.site_name`),
    imageUrl: o["image_url"] === undefined || o["image_url"] === null ? undefined : asStr(o["image_url"], `${p}.image_url`),
    imageWidth: o["image_width"] === undefined || o["image_width"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `image_width must be >= 1, got ${x}`); return x })(o["image_width"], `${p}.image_width`),
    imageHeight: o["image_height"] === undefined || o["image_height"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `image_height must be >= 1, got ${x}`); return x })(o["image_height"], `${p}.image_height`),
    imagePlaceholder: o["image_placeholder"] === undefined || o["image_placeholder"] === null ? undefined : asStr(o["image_placeholder"], `${p}.image_placeholder`),
    finalHost: o["final_host"] === undefined || o["final_host"] === null ? undefined : ((v: unknown, p: string): string => { const x = asStr(v, p); if (!/^(?:(?:[a-z0-9_-]{1,63}\.)+[a-z0-9_-]{1,63}|\[[0-9a-f:.]+\])$/.test(x)) bad(p, `final_host must match ^(?:(?:[a-z0-9_-]{1,63}\.)+[a-z0-9_-]{1,63}|\[[0-9a-f:.]+\])$, got ${JSON.stringify(x)}`); if ([...x].length > 253) bad(p, `final_host must be at most 253 characters, got ${[...x].length}`); return x })(o["final_host"], `${p}.final_host`),
  }
}

export function encodeLinkAttachment(v: LinkAttachment): Record<string, unknown> {
  return compact({
    "kind": "link",
    "url": v.url,
    "title": v.title === undefined ? undefined : v.title,
    "description": v.description === undefined ? undefined : v.description,
    "site_name": v.siteName === undefined ? undefined : v.siteName,
    "image_url": v.imageUrl === undefined ? undefined : v.imageUrl,
    "image_width": v.imageWidth === undefined ? undefined : v.imageWidth,
    "image_height": v.imageHeight === undefined ? undefined : v.imageHeight,
    "image_placeholder": v.imagePlaceholder === undefined ? undefined : v.imagePlaceholder,
    "final_host": v.finalHost === undefined ? undefined : v.finalHost,
  })
}

export interface ReplyRef {
  messageId: Uuid
  authorId: Uuid
  kind: ReplyRefKind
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
  preview: string
  durationMs?: DurationMs
  url?: string
}

export function decodeReplyRef(v: unknown, p = "ReplyRef"): ReplyRef {
  const o = asObj(v, p)
  return {
    messageId: o["message_id"] === undefined || o["message_id"] === null ? bad(`${p}.message_id`, 'required field is missing') : asUuid(o["message_id"], `${p}.message_id`),
    authorId: o["author_id"] === undefined || o["author_id"] === null ? bad(`${p}.author_id`, 'required field is missing') : asUuid(o["author_id"], `${p}.author_id`),
    kind: o["kind"] === undefined || o["kind"] === null ? bad(`${p}.kind`, 'required field is missing') : asReplyRefKind(o["kind"], `${p}.kind`),
    preview: o["preview"] === undefined || o["preview"] === null ? bad(`${p}.preview`, 'required field is missing') : asStr(o["preview"], `${p}.preview`),
    durationMs: o["duration_ms"] === undefined || o["duration_ms"] === null ? undefined : asDurationMs(o["duration_ms"], `${p}.duration_ms`),
    url: o["url"] === undefined || o["url"] === null ? undefined : asStr(o["url"], `${p}.url`),
  }
}

export function encodeReplyRef(v: ReplyRef): Record<string, unknown> {
  return compact({
    "message_id": v.messageId,
    "author_id": v.authorId,
    "kind": v.kind,
    "preview": v.preview,
    "duration_ms": v.durationMs === undefined ? undefined : v.durationMs,
    "url": v.url === undefined ? undefined : v.url,
  })
}

export interface Message {
  id: Uuid
  seq: Seq
  // Where the message sits in the server-global log. Not a dedupe key — that is `id` —
  // and not a cursor a client moves on receipt; see `ServerFrame` and `SyncResponse`
  // (CANT-24).
  logSeq: LogSeq
  conversationId: Uuid
  authorId: Uuid
  at: Timestamp
  text?: string
  attachments?: Attachment[]
  replyTo?: ReplyRef
  state: DeliveryState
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
  readBy?: number
  // Echoed back to the sender only, so a client can match a broadcast message against
  // its own outbox entry when the `ack` and the `message` frame race. Other members
  // never receive it.
  clientId?: Uuid
  editedAt?: Timestamp
  // A tombstone. The row keeps its seq — deleting a message must not renumber the
  // conversation, or every other client's unread arithmetic breaks.
  deleted?: boolean
}

export function decodeMessage(v: unknown, p = "Message"): Message {
  const o = asObj(v, p)
  return {
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : asUuid(o["id"], `${p}.id`),
    seq: o["seq"] === undefined || o["seq"] === null ? bad(`${p}.seq`, 'required field is missing') : asSeq(o["seq"], `${p}.seq`),
    logSeq: o["log_seq"] === undefined || o["log_seq"] === null ? bad(`${p}.log_seq`, 'required field is missing') : asLogSeq(o["log_seq"], `${p}.log_seq`),
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    authorId: o["author_id"] === undefined || o["author_id"] === null ? bad(`${p}.author_id`, 'required field is missing') : asUuid(o["author_id"], `${p}.author_id`),
    at: o["at"] === undefined || o["at"] === null ? bad(`${p}.at`, 'required field is missing') : asTimestamp(o["at"], `${p}.at`),
    text: o["text"] === undefined || o["text"] === null ? undefined : asStr(o["text"], `${p}.text`),
    attachments: o["attachments"] === undefined || o["attachments"] === null ? undefined : asArray(o["attachments"], `${p}.attachments`).map((x, i) => decodeAttachment(x, `${p}.attachments[${i}]`)).filter((x): x is Attachment => x !== null),
    replyTo: o["reply_to"] === undefined || o["reply_to"] === null ? undefined : decodeReplyRef(o["reply_to"], `${p}.reply_to`),
    state: o["state"] === undefined || o["state"] === null ? bad(`${p}.state`, 'required field is missing') : asDeliveryState(o["state"], `${p}.state`),
    readBy: o["read_by"] === undefined || o["read_by"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `read_by must be >= 0, got ${x}`); return x })(o["read_by"], `${p}.read_by`),
    clientId: o["client_id"] === undefined || o["client_id"] === null ? undefined : asUuid(o["client_id"], `${p}.client_id`),
    editedAt: o["edited_at"] === undefined || o["edited_at"] === null ? undefined : asTimestamp(o["edited_at"], `${p}.edited_at`),
    deleted: o["deleted"] === undefined || o["deleted"] === null ? undefined : asBool(o["deleted"], `${p}.deleted`),
  }
}

export function encodeMessage(v: Message): Record<string, unknown> {
  return compact({
    "id": v.id,
    "seq": v.seq,
    "log_seq": v.logSeq,
    "conversation_id": v.conversationId,
    "author_id": v.authorId,
    "at": v.at,
    "text": v.text === undefined ? undefined : v.text,
    "attachments": v.attachments === undefined ? undefined : v.attachments.map((x) => encodeAttachment(x)),
    "reply_to": v.replyTo === undefined ? undefined : encodeReplyRef(v.replyTo),
    "state": v.state,
    "read_by": v.readBy === undefined ? undefined : v.readBy,
    "client_id": v.clientId === undefined ? undefined : v.clientId,
    "edited_at": v.editedAt === undefined ? undefined : v.editedAt,
    "deleted": v.deleted === undefined ? undefined : v.deleted,
  })
}

export interface Conversation {
  id: Uuid
  kind: ConversationKind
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
  name: string
  // OPTIONAL. Present iff kind is direct; absent for kind: group and for kind: self,
  // which has no other member. Names the other member of a direct conversation, resolved
  // the same way name is. An id with no matching User yet means NOT YET KNOWN, never NO
  // SUCH PERSON: on /sync and on a socket introduction this always rides the same page
  // or frame as the User it names; the one exception is POST /conversations/direct's
  // response, closed on the caller's own next /sync page. KIND IS MUTABLE — a third
  // member promotes a direct to a group — so a later record REPLACES this field rather
  // than merging with one already held. A CLIENT TITLES A DIRECT BY THE User THIS ID
  // NAMES, read fresh on every render, not by name (above).
  otherMemberId?: Uuid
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
  memberCount: number
  muted?: boolean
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
  firstUnreadSeq?: Seq
  // Newest seq the server holds for this conversation, or 0 when it holds none yet.
  // INLINE RATHER THAN Seq (CANT-75): Seq's own minimum is 1 because a MESSAGE's ordinal
  // is never 0, and that stays true — but head_seq is not a message's ordinal, it is a
  // fact about the conversation, and a conversation CAN hold none. Find-or-create can
  // hand back a direct conversation the instant it exists, before either member has sent
  // anything into it, and 0 is the honest answer for what a resync would count towards
  // there: nothing yet. What a resync counts towards, and what the numeric resync
  // progress is a fraction of.
  headSeq: number
  // Per-conversation override of the global infinite retention. Absent means keep
  // forever.
  retentionDays?: number
}

export function decodeConversation(v: unknown, p = "Conversation"): Conversation {
  const o = asObj(v, p)
  return {
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : asUuid(o["id"], `${p}.id`),
    kind: o["kind"] === undefined || o["kind"] === null ? bad(`${p}.kind`, 'required field is missing') : asConversationKind(o["kind"], `${p}.kind`),
    name: o["name"] === undefined || o["name"] === null ? bad(`${p}.name`, 'required field is missing') : asStr(o["name"], `${p}.name`),
    otherMemberId: o["other_member_id"] === undefined || o["other_member_id"] === null ? undefined : asUuid(o["other_member_id"], `${p}.other_member_id`),
    memberCount: o["member_count"] === undefined || o["member_count"] === null ? bad(`${p}.member_count`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `member_count must be >= 1, got ${x}`); return x })(o["member_count"], `${p}.member_count`),
    muted: o["muted"] === undefined || o["muted"] === null ? undefined : asBool(o["muted"], `${p}.muted`),
    firstUnreadSeq: o["first_unread_seq"] === undefined || o["first_unread_seq"] === null ? undefined : asSeq(o["first_unread_seq"], `${p}.first_unread_seq`),
    headSeq: o["head_seq"] === undefined || o["head_seq"] === null ? bad(`${p}.head_seq`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `head_seq must be >= 0, got ${x}`); if (x > 9007199254740991) bad(p, `head_seq must be <= 9007199254740991, got ${x}`); return x })(o["head_seq"], `${p}.head_seq`),
    retentionDays: o["retention_days"] === undefined || o["retention_days"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `retention_days must be >= 1, got ${x}`); return x })(o["retention_days"], `${p}.retention_days`),
  }
}

export function encodeConversation(v: Conversation): Record<string, unknown> {
  return compact({
    "id": v.id,
    "kind": v.kind,
    "name": v.name,
    "other_member_id": v.otherMemberId === undefined ? undefined : v.otherMemberId,
    "member_count": v.memberCount,
    "muted": v.muted === undefined ? undefined : v.muted,
    "first_unread_seq": v.firstUnreadSeq === undefined ? undefined : v.firstUnreadSeq,
    "head_seq": v.headSeq,
    "retention_days": v.retentionDays === undefined ? undefined : v.retentionDays,
  })
}

// First frame the client sends after the socket opens. The server answers with `ready`
// or `error`. FRAMES SENT BEFORE `ready` IS RECEIVED ARE ACCEPTED AND ANSWERED — a
// `send` is acked, a `read` is applied; only the server's heartbeat clock waits for
// `ready`, because that is where the interval is announced. A client may issue its
// first `/sync` before the socket is up: in wire version 1 the socket does not resume,
// `/sync` does (CANT-24).
export interface ClientHello {
  readonly type: "hello"
  // The version of THIS schema the client was generated from. The server refuses a
  // version it cannot speak with an `error` frame rather than failing halfway through a
  // session.
  wireVersion: number
  // Stable per install. D2 makes the device the unit of credential and of revocation, so
  // it is the unit here too.
  deviceId: Uuid
  // The client's cursor as it holds it — the `log_seq` of the last `/sync` page it fully
  // received, and nothing else moves it. THE SERVER STREAMS NOTHING IN WIRE VERSION 1
  // (CANT-24 ruling 0): it records this against head, which is the only measurement of
  // reconnect gaps the deployment has, and answers `ready{resumed: false}`. The client
  // catches up over `/sync` from this value whatever `ready` says. Absent means the
  // client holds no cursor and its `/sync` starts at 0. A client that sends a cursor
  // must be prepared for `resumed: false` as the ordinary case — it is not a failure.
  resumeFromLogSeq?: LogSeq
  // Free-form build identifier for logs, e.g. `catenary-web/0.3.1`. Never parsed.
  clientInfo?: string
}

export function decodeClientHello(v: unknown, p = "ClientHello"): ClientHello {
  const o = asObj(v, p)
  return {
    type: "hello",
    wireVersion: o["wire_version"] === undefined || o["wire_version"] === null ? bad(`${p}.wire_version`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `wire_version must be >= 1, got ${x}`); return x })(o["wire_version"], `${p}.wire_version`),
    deviceId: o["device_id"] === undefined || o["device_id"] === null ? bad(`${p}.device_id`, 'required field is missing') : asUuid(o["device_id"], `${p}.device_id`),
    resumeFromLogSeq: o["resume_from_log_seq"] === undefined || o["resume_from_log_seq"] === null ? undefined : asLogSeq(o["resume_from_log_seq"], `${p}.resume_from_log_seq`),
    clientInfo: o["client_info"] === undefined || o["client_info"] === null ? undefined : asStr(o["client_info"], `${p}.client_info`),
  }
}

export function encodeClientHello(v: ClientHello): Record<string, unknown> {
  return compact({
    "type": "hello",
    "wire_version": v.wireVersion,
    "device_id": v.deviceId,
    "resume_from_log_seq": v.resumeFromLogSeq === undefined ? undefined : v.resumeFromLogSeq,
    "client_info": v.clientInfo === undefined ? undefined : v.clientInfo,
  })
}

export interface ServerReady {
  readonly type: "ready"
  sessionId: Uuid
  // The version of THIS schema the server was generated from. Optional and additive
  // (CANT-74): a client that logs an unknown enum value can say how far apart the two
  // ends are instead of only that a value was unknown. Never a signal to change
  // behaviour — the compatibility policy is what the client already does.
  wireVersion?: number
  // Lets a client with a skewed clock render correct relative timestamps by offset
  // rather than trusting its own clock.
  serverTime: Timestamp
  // How often the client must send `ping`. SERVER-DRIVEN ON PURPOSE (R1/IDEA-24): the
  // 30–45 s window sits under Cloudflare's ~100 s idle timeout, and if that constant
  // lived in two clients it would be two constants that drift, with the Flutter one
  // discovered wrong only in the field. Here the number is deployed, not shipped.
  heartbeatIntervalSec: number
  // How many unanswered pings before the client severs deliberately and reconnects. R1
  // sets this at 2. Waiting for the OS to notice a half-open socket is the failure this
  // exists to prevent.
  missedPongLimit: number
  // The head this session attached at — what the client's `/sync` catch-up is counting
  // towards. A value BELOW the client's own cursor means the server's log is behind the
  // client's — a restore, or the wrong server — and the client discards messages,
  // conversations, users and the cursor, then bootstraps from 0 (CANT-24 client
  // obligation 4). Not a signal to stream: the client never decides that from this
  // number, and after `resumed: false` this value does not move the cursor.
  logSeq: LogSeq
  // True only when every visible message above the client's cursor preceded this frame
  // in ascending `log_seq`, so that `log_seq` is now the cursor to hold. THE SERVER DOES
  // NOT SET IT IN WIRE VERSION 1 (CANT-24 ruling 0): the socket does not resume, `/sync`
  // does, and a client that treats `true` as `false` is always correct. False means:
  // catch up over `/sync` from your cursor before trusting anything you render, and do
  // not move the cursor on socket frames — only a `/sync` page moves it (ruling 5).
  resumed: boolean
}

export function decodeServerReady(v: unknown, p = "ServerReady"): ServerReady {
  const o = asObj(v, p)
  return {
    type: "ready",
    sessionId: o["session_id"] === undefined || o["session_id"] === null ? bad(`${p}.session_id`, 'required field is missing') : asUuid(o["session_id"], `${p}.session_id`),
    wireVersion: o["wire_version"] === undefined || o["wire_version"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `wire_version must be >= 1, got ${x}`); return x })(o["wire_version"], `${p}.wire_version`),
    serverTime: o["server_time"] === undefined || o["server_time"] === null ? bad(`${p}.server_time`, 'required field is missing') : asTimestamp(o["server_time"], `${p}.server_time`),
    heartbeatIntervalSec: o["heartbeat_interval_sec"] === undefined || o["heartbeat_interval_sec"] === null ? bad(`${p}.heartbeat_interval_sec`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 5) bad(p, `heartbeat_interval_sec must be >= 5, got ${x}`); if (x > 90) bad(p, `heartbeat_interval_sec must be <= 90, got ${x}`); return x })(o["heartbeat_interval_sec"], `${p}.heartbeat_interval_sec`),
    missedPongLimit: o["missed_pong_limit"] === undefined || o["missed_pong_limit"] === null ? bad(`${p}.missed_pong_limit`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 1) bad(p, `missed_pong_limit must be >= 1, got ${x}`); return x })(o["missed_pong_limit"], `${p}.missed_pong_limit`),
    logSeq: o["log_seq"] === undefined || o["log_seq"] === null ? bad(`${p}.log_seq`, 'required field is missing') : asLogSeq(o["log_seq"], `${p}.log_seq`),
    resumed: o["resumed"] === undefined || o["resumed"] === null ? bad(`${p}.resumed`, 'required field is missing') : asBool(o["resumed"], `${p}.resumed`),
  }
}

export function encodeServerReady(v: ServerReady): Record<string, unknown> {
  return compact({
    "type": "ready",
    "session_id": v.sessionId,
    "wire_version": v.wireVersion === undefined ? undefined : v.wireVersion,
    "server_time": v.serverTime,
    "heartbeat_interval_sec": v.heartbeatIntervalSec,
    "missed_pong_limit": v.missedPongLimit,
    "log_seq": v.logSeq,
    "resumed": v.resumed,
  })
}

// APPLICATION-level heartbeat, sent in both directions. Deliberately not the WebSocket
// protocol's own ping/pong control frames: those are handled inside the transport
// stack, are not observable from application code in a browser at all, and can be
// answered by an intermediary. R1 requires a heartbeat observable from both ends,
// which means it has to be a data frame.
export interface Ping {
  readonly type: "ping"
  // Echoed verbatim in the matching `pong`. Matching by id rather than by arrival order
  // is what makes a missed pong countable — with unmatched pings you cannot tell a lost
  // pong from a slow one.
  id: string
  at?: Timestamp
}

export function decodePing(v: unknown, p = "Ping"): Ping {
  const o = asObj(v, p)
  return {
    type: "ping",
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `id must be at least 1 characters, got ${[...x].length}`); return x })(o["id"], `${p}.id`),
    at: o["at"] === undefined || o["at"] === null ? undefined : asTimestamp(o["at"], `${p}.at`),
  }
}

export function encodePing(v: Ping): Record<string, unknown> {
  return compact({
    "type": "ping",
    "id": v.id,
    "at": v.at === undefined ? undefined : v.at,
  })
}

export interface Pong {
  readonly type: "pong"
  // The id of the ping being answered, verbatim.
  id: string
  at?: Timestamp
}

export function decodePong(v: unknown, p = "Pong"): Pong {
  const o = asObj(v, p)
  return {
    type: "pong",
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `id must be at least 1 characters, got ${[...x].length}`); return x })(o["id"], `${p}.id`),
    at: o["at"] === undefined || o["at"] === null ? undefined : asTimestamp(o["at"], `${p}.at`),
  }
}

export function encodePong(v: Pong): Record<string, unknown> {
  return compact({
    "type": "pong",
    "id": v.id,
    "at": v.at === undefined ? undefined : v.at,
  })
}

export interface OutboundAttachment {
  kind: "voice" | "image" | "link"
  // Handle returned by the upload endpoint. The client sends this, never the media:
  // dimensions, duration, peaks, EXIF stripping and the blurhash are all computed
  // server-side on ingest, so the client cannot report them and cannot get them wrong.
  // For kind `link`, the handle comes from `POST /link-previews`.
  uploadId: Uuid
}

export function decodeOutboundAttachment(v: unknown, p = "OutboundAttachment"): OutboundAttachment {
  const o = asObj(v, p)
  return {
    kind: o["kind"] === undefined || o["kind"] === null ? bad(`${p}.kind`, 'required field is missing') : asOneOf(o["kind"], ["voice","image","link"], `${p}.kind`),
    uploadId: o["upload_id"] === undefined || o["upload_id"] === null ? bad(`${p}.upload_id`, 'required field is missing') : asUuid(o["upload_id"], `${p}.upload_id`),
  }
}

export function encodeOutboundAttachment(v: OutboundAttachment): Record<string, unknown> {
  return compact({
    "kind": v.kind,
    "upload_id": v.uploadId,
  })
}

// `POST /link-previews` (CANT-308): ask the server to fetch the page of a URL being
// composed and return a card the send can bind. Client-authored; the server answers
// 204 for every failure of the fetch itself, so the endpoint is not an oracle for
// which internal addresses exist.
export interface LinkPreviewRequest {
  // The http or https URL the member is composing. Ports other than 80 and 443, userinfo
  // and non-http(s) schemes are a 400.
  url: string
}

export function decodeLinkPreviewRequest(v: unknown, p = "LinkPreviewRequest"): LinkPreviewRequest {
  const o = asObj(v, p)
  return {
    url: o["url"] === undefined || o["url"] === null ? bad(`${p}.url`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length > 2048) bad(p, `url must be at most 2048 characters, got ${[...x].length}`); return x })(o["url"], `${p}.url`),
  }
}

export function encodeLinkPreviewRequest(v: LinkPreviewRequest): Record<string, unknown> {
  return compact({
    "url": v.url,
  })
}

// `200` from `POST /link-previews`: a card exists. Any other outcome of the fetch is
// `204 No Content` with no body.
export interface LinkPreviewResponse {
  // A single-use, uploader-bound handle. The send names it as {kind: "link", upload_id};
  // a handle that no longer resolves is upload_not_found, as for any attachment.
  uploadId: Uuid
  // The card the message will carry, as the server will freeze it.
  preview: LinkAttachment
}

export function decodeLinkPreviewResponse(v: unknown, p = "LinkPreviewResponse"): LinkPreviewResponse {
  const o = asObj(v, p)
  return {
    uploadId: o["upload_id"] === undefined || o["upload_id"] === null ? bad(`${p}.upload_id`, 'required field is missing') : asUuid(o["upload_id"], `${p}.upload_id`),
    preview: o["preview"] === undefined || o["preview"] === null ? bad(`${p}.preview`, 'required field is missing') : decodeLinkAttachment(o["preview"], `${p}.preview`),
  }
}

export function encodeLinkPreviewResponse(v: LinkPreviewResponse): Record<string, unknown> {
  return compact({
    "upload_id": v.uploadId,
    "preview": encodeLinkAttachment(v.preview),
  })
}

export interface ClientSend {
  readonly type: "send"
  // The idempotency key, generated by the client once per logical message and REUSED
  // verbatim on every retry. Same pattern as Switchyard. The server deduplicates on
  // (account, client_id) and answers a duplicate with the original `ack`, so a retry
  // after an ambiguous failure is free and safe — which is what makes an offline outbox
  // correct rather than hopeful.
  //
  // A client that mints a fresh key on retry has re-implemented double-sending.
  clientId: Uuid
  conversationId: Uuid
  text?: string
  attachments?: OutboundAttachment[]
  // Just the id — the server builds the whole ReplyRef from the live source message, so
  // the preview is never a stale copy taken at send time.
  replyToMessageId?: Uuid
}

export function decodeClientSend(v: unknown, p = "ClientSend"): ClientSend {
  const o = asObj(v, p)
  return {
    type: "send",
    clientId: o["client_id"] === undefined || o["client_id"] === null ? bad(`${p}.client_id`, 'required field is missing') : asUuid(o["client_id"], `${p}.client_id`),
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    text: o["text"] === undefined || o["text"] === null ? undefined : asStr(o["text"], `${p}.text`),
    attachments: o["attachments"] === undefined || o["attachments"] === null ? undefined : asArray(o["attachments"], `${p}.attachments`).map((x, i) => decodeOutboundAttachment(x, `${p}.attachments[${i}]`)),
    replyToMessageId: o["reply_to_message_id"] === undefined || o["reply_to_message_id"] === null ? undefined : asUuid(o["reply_to_message_id"], `${p}.reply_to_message_id`),
  }
}

export function encodeClientSend(v: ClientSend): Record<string, unknown> {
  return compact({
    "type": "send",
    "client_id": v.clientId,
    "conversation_id": v.conversationId,
    "text": v.text === undefined ? undefined : v.text,
    "attachments": v.attachments === undefined ? undefined : v.attachments.map((x) => encodeOutboundAttachment(x)),
    "reply_to_message_id": v.replyToMessageId === undefined ? undefined : v.replyToMessageId,
  })
}

// The other half of the send/ack pair. Receiving this moves the outbox entry from
// `sending` to `sent` and fixes its seq.
export interface ServerAck {
  readonly type: "ack"
  // The key from the `send` this answers.
  clientId: Uuid
  messageId: Uuid
  conversationId: Uuid
  seq: Seq
  logSeq: LogSeq
  // The server's timestamp for the message. Authoritative — the client's own send time
  // is never persisted, so two devices with different clocks cannot order a conversation
  // differently.
  at: Timestamp
  // True when this ack replays an earlier send with the same `client_id`. The client
  // treats it identically; it exists so the deduplication path is observable in logs and
  // in R1's zero-duplication test rather than being invisibly correct.
  duplicate?: boolean
}

export function decodeServerAck(v: unknown, p = "ServerAck"): ServerAck {
  const o = asObj(v, p)
  return {
    type: "ack",
    clientId: o["client_id"] === undefined || o["client_id"] === null ? bad(`${p}.client_id`, 'required field is missing') : asUuid(o["client_id"], `${p}.client_id`),
    messageId: o["message_id"] === undefined || o["message_id"] === null ? bad(`${p}.message_id`, 'required field is missing') : asUuid(o["message_id"], `${p}.message_id`),
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    seq: o["seq"] === undefined || o["seq"] === null ? bad(`${p}.seq`, 'required field is missing') : asSeq(o["seq"], `${p}.seq`),
    logSeq: o["log_seq"] === undefined || o["log_seq"] === null ? bad(`${p}.log_seq`, 'required field is missing') : asLogSeq(o["log_seq"], `${p}.log_seq`),
    at: o["at"] === undefined || o["at"] === null ? bad(`${p}.at`, 'required field is missing') : asTimestamp(o["at"], `${p}.at`),
    duplicate: o["duplicate"] === undefined || o["duplicate"] === null ? undefined : asBool(o["duplicate"], `${p}.duplicate`),
  }
}

export function encodeServerAck(v: ServerAck): Record<string, unknown> {
  return compact({
    "type": "ack",
    "client_id": v.clientId,
    "message_id": v.messageId,
    "conversation_id": v.conversationId,
    "seq": v.seq,
    "log_seq": v.logSeq,
    "at": v.at,
    "duplicate": v.duplicate === undefined ? undefined : v.duplicate,
  })
}

// Introduces a conversation, wrapping the existing `Conversation` record. Emitted to
// every attached member session when a conversation's FIRST MESSAGE is delivered,
// IMMEDIATELY BEFORE THAT `message` FRAME ON THE SAME SESSION, carrying the same
// record `/sync` serves, as of the fan-out's snapshot. A RECORD FOR AN ID THE CLIENT
// ALREADY HOLDS REPLACES IT. The introduction over-fires by design, and a second
// record is not a change signal. NOT A FRESHNESS CHANNEL. A later rename, membership
// change or `muted` change is not re-served here — only at the next catch-up. MOVES NO
// CURSOR, like every frame in this union, and MAY ARRIVE BEFORE `ready`.
export interface ServerConversationFrame {
  readonly type: "conversation"
  conversation: Conversation
}

export function decodeServerConversationFrame(v: unknown, p = "ServerConversationFrame"): ServerConversationFrame {
  const o = asObj(v, p)
  return {
    type: "conversation",
    conversation: o["conversation"] === undefined || o["conversation"] === null ? bad(`${p}.conversation`, 'required field is missing') : decodeConversation(o["conversation"], `${p}.conversation`),
  }
}

export function encodeServerConversationFrame(v: ServerConversationFrame): Record<string, unknown> {
  return compact({
    "type": "conversation",
    "conversation": encodeConversation(v.conversation),
  })
}

// Introduces a user referenced by a conversation's first message, wrapping the
// existing `User` record. Emitted to every attached member session when a
// conversation's FIRST MESSAGE is delivered, IMMEDIATELY BEFORE THAT `message` FRAME
// ON THE SAME SESSION, carrying the same record `/sync` serves, as of the fan-out's
// snapshot. A RECORD FOR AN ID THE CLIENT ALREADY HOLDS REPLACES IT. The introduction
// over-fires by design, and a second record is not a change signal. NOT A FRESHNESS
// CHANNEL. A later rename, membership change or `muted` change is not re-served here —
// only at the next catch-up. MOVES NO CURSOR, like every frame in this union, and MAY
// ARRIVE BEFORE `ready`.
export interface ServerUserFrame {
  readonly type: "user"
  user: User
}

export function decodeServerUserFrame(v: unknown, p = "ServerUserFrame"): ServerUserFrame {
  const o = asObj(v, p)
  return {
    type: "user",
    user: o["user"] === undefined || o["user"] === null ? bad(`${p}.user`, 'required field is missing') : decodeUser(o["user"], `${p}.user`),
  }
}

export function encodeServerUserFrame(v: ServerUserFrame): Record<string, unknown> {
  return compact({
    "type": "user",
    "user": encodeUser(v.user),
  })
}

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
export interface ServerMessageFrame {
  readonly type: "message"
  message: Message
}

export function decodeServerMessageFrame(v: unknown, p = "ServerMessageFrame"): ServerMessageFrame {
  const o = asObj(v, p)
  return {
    type: "message",
    message: o["message"] === undefined || o["message"] === null ? bad(`${p}.message`, 'required field is missing') : decodeMessage(o["message"], `${p}.message`),
  }
}

export function encodeServerMessageFrame(v: ServerMessageFrame): Record<string, unknown> {
  return compact({
    "type": "message",
    "message": encodeMessage(v.message),
  })
}

export interface ServerReceipt {
  readonly type: "receipt"
  conversationId: Uuid
  userId: Uuid
  // Read receipts are a high-water mark, never per-message. One frame settles an
  // arbitrary backlog and they cannot arrive out of order in a way that matters, since a
  // lower mark than one already held is simply discarded.
  upToSeq: Seq
}

export function decodeServerReceipt(v: unknown, p = "ServerReceipt"): ServerReceipt {
  const o = asObj(v, p)
  return {
    type: "receipt",
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    userId: o["user_id"] === undefined || o["user_id"] === null ? bad(`${p}.user_id`, 'required field is missing') : asUuid(o["user_id"], `${p}.user_id`),
    upToSeq: o["up_to_seq"] === undefined || o["up_to_seq"] === null ? bad(`${p}.up_to_seq`, 'required field is missing') : asSeq(o["up_to_seq"], `${p}.up_to_seq`),
  }
}

export function encodeServerReceipt(v: ServerReceipt): Record<string, unknown> {
  return compact({
    "type": "receipt",
    "conversation_id": v.conversationId,
    "user_id": v.userId,
    "up_to_seq": v.upToSeq,
  })
}

export interface ClientRead {
  readonly type: "read"
  conversationId: Uuid
  upToSeq: Seq
}

export function decodeClientRead(v: unknown, p = "ClientRead"): ClientRead {
  const o = asObj(v, p)
  return {
    type: "read",
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    upToSeq: o["up_to_seq"] === undefined || o["up_to_seq"] === null ? bad(`${p}.up_to_seq`, 'required field is missing') : asSeq(o["up_to_seq"], `${p}.up_to_seq`),
  }
}

export function encodeClientRead(v: ClientRead): Record<string, unknown> {
  return compact({
    "type": "read",
    "conversation_id": v.conversationId,
    "up_to_seq": v.upToSeq,
  })
}

export interface ClientTyping {
  readonly type: "typing"
  conversationId: Uuid
  state: TypingState
}

export function decodeClientTyping(v: unknown, p = "ClientTyping"): ClientTyping {
  const o = asObj(v, p)
  return {
    type: "typing",
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    state: o["state"] === undefined || o["state"] === null ? bad(`${p}.state`, 'required field is missing') : asTypingState(o["state"], `${p}.state`),
  }
}

export function encodeClientTyping(v: ClientTyping): Record<string, unknown> {
  return compact({
    "type": "typing",
    "conversation_id": v.conversationId,
    "state": v.state,
  })
}

export interface ServerTyping {
  readonly type: "typing"
  conversationId: Uuid
  // Who is currently typing, IN THE ORDER THEY STARTED. The order is normative because
  // spec card F's naming rule depends on it: one person is a first name, two or three
  // are comma-separated in start order, four or more collapse to "Several people"
  // because past three the list churns faster than it can be read. Sorting this list in
  // a client silently changes the rendered string, which is exactly the kind of
  // divergence R4 exists to prevent — the rule is shared, so its input has to be too.
  userIds: Uuid[]
}

export function decodeServerTyping(v: unknown, p = "ServerTyping"): ServerTyping {
  const o = asObj(v, p)
  return {
    type: "typing",
    conversationId: o["conversation_id"] === undefined || o["conversation_id"] === null ? bad(`${p}.conversation_id`, 'required field is missing') : asUuid(o["conversation_id"], `${p}.conversation_id`),
    userIds: o["user_ids"] === undefined || o["user_ids"] === null ? bad(`${p}.user_ids`, 'required field is missing') : asArray(o["user_ids"], `${p}.user_ids`).map((x, i) => asUuid(x, `${p}.user_ids[${i}]`)),
  }
}

export function encodeServerTyping(v: ServerTyping): Record<string, unknown> {
  return compact({
    "type": "typing",
    "conversation_id": v.conversationId,
    "user_ids": v.userIds.map((x) => x),
  })
}

export interface ServerError {
  readonly type: "error"
  code: ErrorCode
  // Human-readable, for logs and for the inline error on a failed send. The canvas shows
  // send failures inline on the message, never as a toast.
  message: string
  // Whether re-sending the identical frame could succeed. This is the server's
  // judgement, not the client's guess: `rate_limited` is retryable, `not_a_member` is
  // not, and a client that retried the latter forever would look exactly like a client
  // with no error handling.
  retryable: boolean
  // Present when the error is attributable to a specific `send`, so the right outbox
  // entry goes to `failed` instead of all of them.
  clientId?: Uuid
  retryAfterSec?: number
}

export function decodeServerError(v: unknown, p = "ServerError"): ServerError {
  const o = asObj(v, p)
  return {
    type: "error",
    code: o["code"] === undefined || o["code"] === null ? bad(`${p}.code`, 'required field is missing') : asErrorCode(o["code"], `${p}.code`),
    message: o["message"] === undefined || o["message"] === null ? bad(`${p}.message`, 'required field is missing') : asStr(o["message"], `${p}.message`),
    retryable: o["retryable"] === undefined || o["retryable"] === null ? bad(`${p}.retryable`, 'required field is missing') : asBool(o["retryable"], `${p}.retryable`),
    clientId: o["client_id"] === undefined || o["client_id"] === null ? undefined : asUuid(o["client_id"], `${p}.client_id`),
    retryAfterSec: o["retry_after_sec"] === undefined || o["retry_after_sec"] === null ? undefined : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `retry_after_sec must be >= 0, got ${x}`); return x })(o["retry_after_sec"], `${p}.retry_after_sec`),
  }
}

export function encodeServerError(v: ServerError): Record<string, unknown> {
  return compact({
    "type": "error",
    "code": v.code,
    "message": v.message,
    "retryable": v.retryable,
    "client_id": v.clientId === undefined ? undefined : v.clientId,
    "retry_after_sec": v.retryAfterSec === undefined ? undefined : v.retryAfterSec,
  })
}

// The gap since what this session last delivered could not be streamed exactly — it
// exceeded the bound, or a conversation, member or user changed inside it — and the
// client must catch up over `/sync` from its cursor. NEVER SENT IN ANSWER TO A HELLO:
// a hello is answered by `ready` alone (CANT-24). Naming this as its own frame rather
// than letting the client infer it from a short stream is deliberate: silent partial
// resume is how a client ends up confidently missing messages. Catch-up is re-entrant:
// it ends at the first `/sync` page reporting `has_more: false` whose request was
// issued AFTER this frame arrived, because a page requested before it may be bounded
// by a head below this frame's `log_seq` (CANT-24 client obligation 3).
export interface ServerResyncRequired {
  readonly type: "resync_required"
  reason: ResyncReason
  // The server's current head, so the client knows what it is syncing towards.
  logSeq: LogSeq
}

export function decodeServerResyncRequired(v: unknown, p = "ServerResyncRequired"): ServerResyncRequired {
  const o = asObj(v, p)
  return {
    type: "resync_required",
    reason: o["reason"] === undefined || o["reason"] === null ? bad(`${p}.reason`, 'required field is missing') : asResyncReason(o["reason"], `${p}.reason`),
    logSeq: o["log_seq"] === undefined || o["log_seq"] === null ? bad(`${p}.log_seq`, 'required field is missing') : asLogSeq(o["log_seq"], `${p}.log_seq`),
  }
}

export function encodeServerResyncRequired(v: ServerResyncRequired): Record<string, unknown> {
  return compact({
    "type": "resync_required",
    "reason": v.reason,
    "log_seq": v.logSeq,
  })
}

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
export interface SyncResponse {
  // The cursor to send on the NEXT call. Always the caller's new high-water mark — not
  // the server's head, which may be further along when `has_more` is true. Deriving this
  // client-side by maxing over `messages` is wrong the moment a page contains no
  // messages the client can see.
  logSeq: LogSeq
  // Ascending by log_seq. The ordering is normative so a client can apply the page as a
  // stream and stop anywhere without leaving a hole behind its cursor.
  messages: Message[]
  // Every conversation touched by this page, plus any whose metadata changed — head_seq,
  // first_unread_seq, membership. A client learns about a brand-new conversation here,
  // which is why the sync cursor cannot be a per-conversation map.
  conversations: Conversation[]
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
  users: User[]
  // Call again with the returned `log_seq`. The resync UI renders numeric progress
  // rather than a spinner, which is only possible because `Conversation.head_seq` says
  // what it is counting towards.
  hasMore: boolean
  serverTime: Timestamp
}

export function decodeSyncResponse(v: unknown, p = "SyncResponse"): SyncResponse {
  const o = asObj(v, p)
  return {
    logSeq: o["log_seq"] === undefined || o["log_seq"] === null ? bad(`${p}.log_seq`, 'required field is missing') : asLogSeq(o["log_seq"], `${p}.log_seq`),
    messages: o["messages"] === undefined || o["messages"] === null ? bad(`${p}.messages`, 'required field is missing') : asArray(o["messages"], `${p}.messages`).map((x, i) => decodeMessage(x, `${p}.messages[${i}]`)),
    conversations: o["conversations"] === undefined || o["conversations"] === null ? bad(`${p}.conversations`, 'required field is missing') : asArray(o["conversations"], `${p}.conversations`).map((x, i) => decodeConversation(x, `${p}.conversations[${i}]`)),
    users: o["users"] === undefined || o["users"] === null ? bad(`${p}.users`, 'required field is missing') : asArray(o["users"], `${p}.users`).map((x, i) => decodeUser(x, `${p}.users[${i}]`)),
    hasMore: o["has_more"] === undefined || o["has_more"] === null ? bad(`${p}.has_more`, 'required field is missing') : asBool(o["has_more"], `${p}.has_more`),
    serverTime: o["server_time"] === undefined || o["server_time"] === null ? bad(`${p}.server_time`, 'required field is missing') : asTimestamp(o["server_time"], `${p}.server_time`),
  }
}

export function encodeSyncResponse(v: SyncResponse): Record<string, unknown> {
  return compact({
    "log_seq": v.logSeq,
    "messages": v.messages.map((x) => encodeMessage(x)),
    "conversations": v.conversations.map((x) => encodeConversation(x)),
    "users": v.users.map((x) => encodeUser(x)),
    "has_more": v.hasMore,
    "server_time": v.serverTime,
  })
}

// `POST /enroll` — a new install redeeming its enrollment token. The only
// unauthenticated credential-minting request this service has.
//
// CANT-28. Every refusal of it answers identically — unknown token, expired, already
// redeemed, deactivated account — so that a prober learns nothing from the response
// about which of those it hit. A server that issues tokens to signed-in devices
// (`DeviceEnrollmentResponse`) MUST also refuse one whose minting device has since
// been revoked, with that same answer (CANT-366). The log distinguishes the causes.
export interface EnrollRequest {
  // The bootstrap credential, redeemable exactly once. It is issued through the
  // provisioning surface (Purser's Provision, or a host command) — R6: at provisioning
  // time the person has zero devices, so this is the only credential that can exist —
  // and it is one string, which is what lets Purser stay out of the device model
  // entirely. A server that offers `POST /devices/enrollment` also issues one to a
  // signed-in person adding a device (`DeviceEnrollmentResponse.enrollment_token`); it
  // is redeemed the same way.
  enrollmentToken: Token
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
  deviceName: string
}

export function decodeEnrollRequest(v: unknown, p = "EnrollRequest"): EnrollRequest {
  const o = asObj(v, p)
  return {
    enrollmentToken: o["enrollment_token"] === undefined || o["enrollment_token"] === null ? bad(`${p}.enrollment_token`, 'required field is missing') : asToken(o["enrollment_token"], `${p}.enrollment_token`),
    deviceName: o["device_name"] === undefined || o["device_name"] === null ? bad(`${p}.device_name`, 'required field is missing') : asStr(o["device_name"], `${p}.device_name`),
  }
}

export function encodeEnrollRequest(v: EnrollRequest): Record<string, unknown> {
  return compact({
    "enrollment_token": v.enrollmentToken,
    "device_name": v.deviceName,
  })
}

// `POST /enroll` — the first credential pair, returned exactly once. The plaintext
// tokens are in this response and nowhere else: the server keeps only hashes, so a
// client that loses this body enrolls again rather than recovering it.
export interface EnrollResponse {
  // Who this device now speaks as. The client needs it before its first `/sync` page,
  // because `Message.author_id` is the only thing that distinguishes a message you wrote
  // from one you did not — and every read-state rule in the protocol turns on that
  // distinction.
  userId: Uuid
  // This install's identity, minted here and stable for its life. It is what
  // `ClientHello.device_id` carries and what a revocation names, so the enrollment
  // response is the one place a client learns it.
  deviceId: Uuid
  // Presented on every authenticated request, and on the socket upgrade as the second
  // `Sec-WebSocket-Protocol` value. Opaque: the server stores a hash and looks it up
  // (ruling 0), so revocation takes effect on the next request rather than at the next
  // expiry.
  accessToken: Token
  // When the access token stops being accepted. Served rather than left for the client
  // to compute from a lifetime it hard-codes, which is how the two drift apart when the
  // lifetime changes.
  //
  // Under ruling 2 this does NOT bound a live socket: a session authorized at accept
  // outlives the credential that opened it, and is ended by revocation rather than by
  // expiry.
  accessExpiresAt: Timestamp
  // Exchanged for the next access token, one per device. Single-use: presenting it
  // yields a new pair and marks this one replaced, so a second presentation of the same
  // string is refused. CANT-29 owns what happens next — a replay invalidates the family
  // rather than just the request.
  refreshToken: Token
  // When the refresh token stops being exchangeable, after which the device enrolls
  // again. Long enough that a phone in normal use never re-authenticates; short enough
  // that a device forgotten in a drawer falls out of the account on its own.
  refreshExpiresAt: Timestamp
}

export function decodeEnrollResponse(v: unknown, p = "EnrollResponse"): EnrollResponse {
  const o = asObj(v, p)
  return {
    userId: o["user_id"] === undefined || o["user_id"] === null ? bad(`${p}.user_id`, 'required field is missing') : asUuid(o["user_id"], `${p}.user_id`),
    deviceId: o["device_id"] === undefined || o["device_id"] === null ? bad(`${p}.device_id`, 'required field is missing') : asUuid(o["device_id"], `${p}.device_id`),
    accessToken: o["access_token"] === undefined || o["access_token"] === null ? bad(`${p}.access_token`, 'required field is missing') : asToken(o["access_token"], `${p}.access_token`),
    accessExpiresAt: o["access_expires_at"] === undefined || o["access_expires_at"] === null ? bad(`${p}.access_expires_at`, 'required field is missing') : asTimestamp(o["access_expires_at"], `${p}.access_expires_at`),
    refreshToken: o["refresh_token"] === undefined || o["refresh_token"] === null ? bad(`${p}.refresh_token`, 'required field is missing') : asToken(o["refresh_token"], `${p}.refresh_token`),
    refreshExpiresAt: o["refresh_expires_at"] === undefined || o["refresh_expires_at"] === null ? bad(`${p}.refresh_expires_at`, 'required field is missing') : asTimestamp(o["refresh_expires_at"], `${p}.refresh_expires_at`),
  }
}

export function encodeEnrollResponse(v: EnrollResponse): Record<string, unknown> {
  return compact({
    "user_id": v.userId,
    "device_id": v.deviceId,
    "access_token": v.accessToken,
    "access_expires_at": v.accessExpiresAt,
    "refresh_token": v.refreshToken,
    "refresh_expires_at": v.refreshExpiresAt,
  })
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
export interface RefreshRequest {
  // The refresh token this device last received. Presenting one that has already been
  // exchanged is a replay, and CANT-29 answers it by invalidating the family rather than
  // the request.
  refreshToken: Token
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
  proposedRefreshToken?: Token
}

export function decodeRefreshRequest(v: unknown, p = "RefreshRequest"): RefreshRequest {
  const o = asObj(v, p)
  return {
    refreshToken: o["refresh_token"] === undefined || o["refresh_token"] === null ? bad(`${p}.refresh_token`, 'required field is missing') : asToken(o["refresh_token"], `${p}.refresh_token`),
    proposedRefreshToken: o["proposed_refresh_token"] === undefined || o["proposed_refresh_token"] === null ? undefined : asToken(o["proposed_refresh_token"], `${p}.proposed_refresh_token`),
  }
}

export function encodeRefreshRequest(v: RefreshRequest): Record<string, unknown> {
  return compact({
    "refresh_token": v.refreshToken,
    "proposed_refresh_token": v.proposedRefreshToken === undefined ? undefined : v.proposedRefreshToken,
  })
}

// `POST /refresh` — the next pair. THE REFRESH TOKEN IS ALWAYS NEW: this exchange
// rotates, so a client that keeps presenting the one it started with is refused on its
// second call. A response that returned the same refresh token would be a non-rotating
// credential wearing a rotating one's name, which is the shape CANT-28 exists to rule
// out.
export interface RefreshResponse {
  // Presented on every authenticated request, and on the socket upgrade as the second
  // `Sec-WebSocket-Protocol` value. Opaque: the server stores a hash and looks it up
  // (ruling 0), so revocation takes effect on the next request rather than at the next
  // expiry.
  accessToken: Token
  // When the access token stops being accepted. Served rather than left for the client
  // to compute from a lifetime it hard-codes, which is how the two drift apart when the
  // lifetime changes.
  //
  // Under ruling 2 this does NOT bound a live socket: a session authorized at accept
  // outlives the credential that opened it, and is ended by revocation rather than by
  // expiry.
  accessExpiresAt: Timestamp
  // Exchanged for the next access token, one per device. Single-use: presenting it
  // yields a new pair and marks this one replaced, so a second presentation of the same
  // string is refused. CANT-29 owns what happens next — a replay invalidates the family
  // rather than just the request.
  refreshToken: Token
  // When the refresh token stops being exchangeable, after which the device enrolls
  // again. Long enough that a phone in normal use never re-authenticates; short enough
  // that a device forgotten in a drawer falls out of the account on its own.
  refreshExpiresAt: Timestamp
}

export function decodeRefreshResponse(v: unknown, p = "RefreshResponse"): RefreshResponse {
  const o = asObj(v, p)
  return {
    accessToken: o["access_token"] === undefined || o["access_token"] === null ? bad(`${p}.access_token`, 'required field is missing') : asToken(o["access_token"], `${p}.access_token`),
    accessExpiresAt: o["access_expires_at"] === undefined || o["access_expires_at"] === null ? bad(`${p}.access_expires_at`, 'required field is missing') : asTimestamp(o["access_expires_at"], `${p}.access_expires_at`),
    refreshToken: o["refresh_token"] === undefined || o["refresh_token"] === null ? bad(`${p}.refresh_token`, 'required field is missing') : asToken(o["refresh_token"], `${p}.refresh_token`),
    refreshExpiresAt: o["refresh_expires_at"] === undefined || o["refresh_expires_at"] === null ? bad(`${p}.refresh_expires_at`, 'required field is missing') : asTimestamp(o["refresh_expires_at"], `${p}.refresh_expires_at`),
  }
}

export function encodeRefreshResponse(v: RefreshResponse): Record<string, unknown> {
  return compact({
    "access_token": v.accessToken,
    "access_expires_at": v.accessExpiresAt,
    "refresh_token": v.refreshToken,
    "refresh_expires_at": v.refreshExpiresAt,
  })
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
export interface Device {
  // This install's identity, minted at enrollment and stable for its life. It is what
  // `ClientHello.device_id` carries and what a revocation names, so it is also what a
  // client sends back to revoke one.
  id: Uuid
  // What this install called itself at enrollment — the `device_name` on
  // `EnrollRequest`. A revocation list is unusable if the rows do not say which phone
  // they are, which is why `devices.name` is NOT NULL and why enrollment refuses an
  // empty one.
  //
  // NOT LENGTH-BOUNDED HERE, on the same reasoning `EnrollRequest.device_name` records
  // for the identical value: the bound is `MaxDeviceNameBytes`, a server policy free to
  // change without touching this schema, and not a protocol invariant every generated
  // decoder should enforce forever.
  name: string
  // When this device enrolled. The oldest-first ordering a device list has.
  // `last_seen_at` is the separate, coarser answer to whether an install is still in
  // use.
  createdAt: Timestamp
  // When this device was revoked, or ABSENT if it is still live. Absent-means-live
  // rather than a `revoked` boolean, because the moment is what a person reading the
  // list actually wants and a boolean would throw it away.
  revokedAt?: Timestamp
  // What kind of install this is, as the install reported it on its last launch.
  // Self-reported and display-only: nothing authorizes on it. Absent means the install
  // has never reported (an older build, or a device that has not launched since this
  // field existed), and a client renders that as a dash rather than guessing. A decoded
  // `unknown` (a kind a newer server added) renders the same dash, so TypeScript and
  // Dart draw it identically.
  kind?: DeviceKind
  // A short label the install gave for itself on its last launch, such as `FIREFOX ·
  // LINUX` or `CATENARY 0.9`, for the person's own device list. Self-reported,
  // display-only and length-bounded by server policy (`MaxDeviceClientBytes`, not a
  // protocol invariant). Absent means never reported.
  client?: string
  // When this device last authenticated, to a precision of five minutes: the server
  // writes it at most once per five minutes per device. Absent means never seen. A
  // client holding a Device refreshes this by re-reading `GET /devices`; nothing
  // re-emits it over the socket and `/sync` does not carry it, so a held value is at
  // most the time since the client's last read plus five minutes old, and a bootstrap is
  // simply a fresh `GET /devices`. A client must not treat a stale value as a claim that
  // the device is idle.
  lastSeenAt?: Timestamp
  // The `id` of the device that asked for the token this device enrolled with, through
  // `POST /devices/enrollment`. It is a device on the same account, so it is in the same
  // list, revoked ones included. Fixed at enrollment. ABSENT for a device enrolled with
  // a token from the provisioning surface or a host command, for one enrolled before the
  // server recorded this, and from a server that does not record it, so absence says
  // nothing about who enrolled the device and a client draws nothing for it (CANT-366).
  addedBy?: Uuid
}

export function decodeDevice(v: unknown, p = "Device"): Device {
  const o = asObj(v, p)
  return {
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : asUuid(o["id"], `${p}.id`),
    name: o["name"] === undefined || o["name"] === null ? bad(`${p}.name`, 'required field is missing') : asStr(o["name"], `${p}.name`),
    createdAt: o["created_at"] === undefined || o["created_at"] === null ? bad(`${p}.created_at`, 'required field is missing') : asTimestamp(o["created_at"], `${p}.created_at`),
    revokedAt: o["revoked_at"] === undefined || o["revoked_at"] === null ? undefined : asTimestamp(o["revoked_at"], `${p}.revoked_at`),
    kind: o["kind"] === undefined || o["kind"] === null ? undefined : asDeviceKind(o["kind"], `${p}.kind`),
    client: o["client"] === undefined || o["client"] === null ? undefined : asStr(o["client"], `${p}.client`),
    lastSeenAt: o["last_seen_at"] === undefined || o["last_seen_at"] === null ? undefined : asTimestamp(o["last_seen_at"], `${p}.last_seen_at`),
    addedBy: o["added_by"] === undefined || o["added_by"] === null ? undefined : asUuid(o["added_by"], `${p}.added_by`),
  }
}

export function encodeDevice(v: Device): Record<string, unknown> {
  return compact({
    "id": v.id,
    "name": v.name,
    "created_at": v.createdAt,
    "revoked_at": v.revokedAt === undefined ? undefined : v.revokedAt,
    "kind": v.kind === undefined ? undefined : v.kind,
    "client": v.client === undefined ? undefined : v.client,
    "last_seen_at": v.lastSeenAt === undefined ? undefined : v.lastSeenAt,
    "added_by": v.addedBy === undefined ? undefined : v.addedBy,
  })
}

// `GET /devices` — the caller's own devices.
//
// EMPTY IS AN ORDINARY ANSWER, not an error. A bot has no device and never enrolls
// one, so a bot token gets `{"devices": []}` rather than a refusal — a caller with
// nothing to list is a different thing from a caller who may not look.
export interface DeviceListResponse {
  // Every device on the CALLER'S OWN account, oldest first, revoked ones included. Never
  // another account's: this is a self-service surface and the caller's identity comes
  // from the credential, never from anything in the request.
  devices: Device[]
  // True when this server would let this caller mint a token with `POST
  // /devices/enrollment`. ABSENT or false means no, which is what a server without the
  // route, or with it switched off, answers by omitting the field. A client offers an
  // add-a-device control only when this is true, and MUST NOT call that route to find
  // out, because a call that succeeds mints a real token and replaces any unused one. It
  // takes the value from each list it reads, so a later list that omits it withdraws an
  // earlier true; nothing re-emits it over the socket and `/sync` does not carry it
  // (CANT-366).
  canAddDevice?: boolean
}

export function decodeDeviceListResponse(v: unknown, p = "DeviceListResponse"): DeviceListResponse {
  const o = asObj(v, p)
  return {
    devices: o["devices"] === undefined || o["devices"] === null ? bad(`${p}.devices`, 'required field is missing') : asArray(o["devices"], `${p}.devices`).map((x, i) => decodeDevice(x, `${p}.devices[${i}]`)),
    canAddDevice: o["can_add_device"] === undefined || o["can_add_device"] === null ? undefined : asBool(o["can_add_device"], `${p}.can_add_device`),
  }
}

export function encodeDeviceListResponse(v: DeviceListResponse): Record<string, unknown> {
  return compact({
    "devices": v.devices.map((x) => encodeDevice(x)),
    "can_add_device": v.canAddDevice === undefined ? undefined : v.canAddDevice,
  })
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
export interface DeviceEnrollmentResponse {
  // The new device's enrollment token, redeemed at `POST /enroll` as
  // `EnrollRequest.enrollment_token`. Returned in this response and nowhere else: the
  // server keeps only its hash, so a person who loses it mints another.
  enrollmentToken: Token
  // When the token stops being redeemable. A client renders the time left from this and
  // never from a lifetime of its own.
  enrollmentExpiresAt: Timestamp
  // The same token as an invitation link, `<origin>/#enroll=<token>`, meant to be copied
  // to the new install. `<origin>` is an `https` origin the server is configured with,
  // never one taken from the request, because the host a browser reached the server on
  // may not be one a phone can use. The token is in the fragment, which is not sent in
  // an HTTP request.
  link: string
}

export function decodeDeviceEnrollmentResponse(v: unknown, p = "DeviceEnrollmentResponse"): DeviceEnrollmentResponse {
  const o = asObj(v, p)
  return {
    enrollmentToken: o["enrollment_token"] === undefined || o["enrollment_token"] === null ? bad(`${p}.enrollment_token`, 'required field is missing') : asToken(o["enrollment_token"], `${p}.enrollment_token`),
    enrollmentExpiresAt: o["enrollment_expires_at"] === undefined || o["enrollment_expires_at"] === null ? bad(`${p}.enrollment_expires_at`, 'required field is missing') : asTimestamp(o["enrollment_expires_at"], `${p}.enrollment_expires_at`),
    link: o["link"] === undefined || o["link"] === null ? bad(`${p}.link`, 'required field is missing') : asStr(o["link"], `${p}.link`),
  }
}

export function encodeDeviceEnrollmentResponse(v: DeviceEnrollmentResponse): Record<string, unknown> {
  return compact({
    "enrollment_token": v.enrollmentToken,
    "enrollment_expires_at": v.enrollmentExpiresAt,
    "link": v.link,
  })
}

// `PATCH /devices/{id}` — the caller renames one of their own devices and/or reports
// what it is. At least one field must be present (the server answers 400 otherwise).
// Every field is applied or none. A device that is not the caller's, does not exist or
// is revoked gets the same 204 as success, for the reason `POST /devices/{id}/revoke`
// gives.
export interface DevicePatchRequest {
  // The new name for this install in the person's own device list. Absent leaves the
  // stored name unchanged. A revocation list is unusable if the rows do not say which
  // phone they are, so an empty name is refused, as at enrollment.
  //
  // NOT LENGTH-BOUNDED HERE, on the same reasoning `EnrollRequest.device_name` records:
  // the bound is `MaxDeviceNameBytes`, the same server policy enrollment applies, and
  // not a protocol invariant every generated decoder should enforce forever.
  name?: string
  // What kind of install this is, as the install reported it on its last launch.
  // Self-reported and display-only: nothing authorizes on it. Absent leaves the stored
  // value unchanged; a PATCH never clears it. The values are those of `Device.kind`; a
  // plain string with a pattern here rather than that enum, because a client-authored
  // type cannot share an enum with a server-emitted one.
  kind?: string
  // A short label the install gave for itself on its last launch, such as `FIREFOX ·
  // LINUX` or `CATENARY 0.9`, for the person's own device list. Self-reported,
  // display-only and length-bounded by server policy (`MaxDeviceClientBytes`, not a
  // protocol invariant). Absent leaves the stored value unchanged; a PATCH never clears
  // it.
  client?: string
}

export function decodeDevicePatchRequest(v: unknown, p = "DevicePatchRequest"): DevicePatchRequest {
  const o = asObj(v, p)
  return {
    name: o["name"] === undefined || o["name"] === null ? undefined : asStr(o["name"], `${p}.name`),
    kind: o["kind"] === undefined || o["kind"] === null ? undefined : ((v: unknown, p: string): string => { const x = asStr(v, p); if (!/^(web|android|desktop)$/.test(x)) bad(p, `kind must match ^(web|android|desktop)$, got ${JSON.stringify(x)}`); return x })(o["kind"], `${p}.kind`),
    client: o["client"] === undefined || o["client"] === null ? undefined : asStr(o["client"], `${p}.client`),
  }
}

export function encodeDevicePatchRequest(v: DevicePatchRequest): Record<string, unknown> {
  return compact({
    "name": v.name === undefined ? undefined : v.name,
    "kind": v.kind === undefined ? undefined : v.kind,
    "client": v.client === undefined ? undefined : v.client,
  })
}

// `POST /devices/revoke-others` — sign out everywhere else. The calling device is
// identified by its credential, never by the request, so a body is neither needed nor
// read. The count is informational: a client renders its device list from a fresh `GET
// /devices`, never from this number, because a device may have enrolled or been
// revoked between the call and the read.
export interface DeviceRevokeOthersResponse {
  // How many of the caller's devices this call revoked: every live device except the one
  // whose credential made the call. 0 means there was nothing to revoke, which is an
  // ordinary answer and the answer to a repeat of the same call.
  revoked: number
}

export function decodeDeviceRevokeOthersResponse(v: unknown, p = "DeviceRevokeOthersResponse"): DeviceRevokeOthersResponse {
  const o = asObj(v, p)
  return {
    revoked: o["revoked"] === undefined || o["revoked"] === null ? bad(`${p}.revoked`, 'required field is missing') : ((v: unknown, p: string): number => { const x = asInt(v, p); if (x < 0) bad(p, `revoked must be >= 0, got ${x}`); if (x > 9007199254740991) bad(p, `revoked must be <= 9007199254740991, got ${x}`); return x })(o["revoked"], `${p}.revoked`),
  }
}

export function encodeDeviceRevokeOthersResponse(v: DeviceRevokeOthersResponse): Record<string, unknown> {
  return compact({
    "revoked": v.revoked,
  })
}

// PUT /conversations/{id}/mute (CANT-53). Sets whether the CALLER is notified about
// this conversation: a muted member is not sent a push wake, and reads
// Conversation.muted on every device from its next /sync. It changes nothing for any
// other member, and nothing about what they are sent or may read.
export interface ConversationMuteRequest {
  muted: boolean
}

export function decodeConversationMuteRequest(v: unknown, p = "ConversationMuteRequest"): ConversationMuteRequest {
  const o = asObj(v, p)
  return {
    muted: o["muted"] === undefined || o["muted"] === null ? bad(`${p}.muted`, 'required field is missing') : asBool(o["muted"], `${p}.muted`),
  }
}

export function encodeConversationMuteRequest(v: ConversationMuteRequest): Record<string, unknown> {
  return compact({
    "muted": v.muted,
  })
}

// `PUT /push-token` — the calling device registers, or replaces, the token a wake is
// sent to. The device is identified by its credential, never by the request, so one
// device cannot set another's. Sent on every launch and whenever the platform rotates
// the token; repeating it is harmless. `DELETE /push-token` takes no body and removes
// the calling device's registration. A revoked device is sent no wakes whatever it
// registered.
export interface PushTokenRequest {
  // The push registration token this install's platform gave it (an FCM registration
  // token on Android). An opaque string that routes a wake to one install; it is not a
  // credential to this service and authorizes nothing here. Length-bounded by server
  // policy (`MaxPushTokenBytes`, not a protocol invariant).
  token: string
}

export function decodePushTokenRequest(v: unknown, p = "PushTokenRequest"): PushTokenRequest {
  const o = asObj(v, p)
  return {
    token: o["token"] === undefined || o["token"] === null ? bad(`${p}.token`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if (!/^\S+$/.test(x)) bad(p, `token must match ^\S+$, got ${JSON.stringify(x)}`); return x })(o["token"], `${p}.token`),
  }
}

export function encodePushTokenRequest(v: PushTokenRequest): Record<string, unknown> {
  return compact({
    "token": v.token,
  })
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
export interface MessageSendRequest {
  // The idempotency key, generated by the caller once per logical message and REUSED
  // verbatim on every retry — the same rule as ClientSend.client_id. The server
  // deduplicates on (account, client_id) and answers a duplicate with the original
  // Message, so a retry after an ambiguous failure is free and safe. A cron-driven bot
  // needs this MORE than a phone does: it retries mechanically, on a timer, possibly
  // from two replicas, and a client that mints a fresh key on retry has re-implemented
  // double-sending.
  clientId: Uuid
  text?: string
  attachments?: OutboundAttachment[]
  // Just the id — the server builds the whole ReplyRef from the live source message, the
  // same rule ClientSend.reply_to_message_id states.
  replyToMessageId?: Uuid
}

export function decodeMessageSendRequest(v: unknown, p = "MessageSendRequest"): MessageSendRequest {
  const o = asObj(v, p)
  return {
    clientId: o["client_id"] === undefined || o["client_id"] === null ? bad(`${p}.client_id`, 'required field is missing') : asUuid(o["client_id"], `${p}.client_id`),
    text: o["text"] === undefined || o["text"] === null ? undefined : asStr(o["text"], `${p}.text`),
    attachments: o["attachments"] === undefined || o["attachments"] === null ? undefined : asArray(o["attachments"], `${p}.attachments`).map((x, i) => decodeOutboundAttachment(x, `${p}.attachments[${i}]`)),
    replyToMessageId: o["reply_to_message_id"] === undefined || o["reply_to_message_id"] === null ? undefined : asUuid(o["reply_to_message_id"], `${p}.reply_to_message_id`),
  }
}

export function encodeMessageSendRequest(v: MessageSendRequest): Record<string, unknown> {
  return compact({
    "client_id": v.clientId,
    "text": v.text === undefined ? undefined : v.text,
    "attachments": v.attachments === undefined ? undefined : v.attachments.map((x) => encodeOutboundAttachment(x)),
    "reply_to_message_id": v.replyToMessageId === undefined ? undefined : v.replyToMessageId,
  })
}

// `POST /conversations/direct` — find-or-create the direct conversation with a handle,
// so a bot can message someone it has never spoken to without already knowing a
// conversation id. Returns the same Conversation either way (CANT-75); the caller
// cannot tell from the response alone whether this call created it.
export interface DirectConversationRequest {
  // The other member's handle. Find-or-create: an existing direct conversation between
  // the caller and this handle is returned unchanged, and a pair that has never spoken
  // gets one conversations row and two conversation_members rows, atomically, so two
  // concurrent requests for the same pair cannot create two conversations.
  handle: string
}

export function decodeDirectConversationRequest(v: unknown, p = "DirectConversationRequest"): DirectConversationRequest {
  const o = asObj(v, p)
  return {
    handle: o["handle"] === undefined || o["handle"] === null ? bad(`${p}.handle`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `handle must be at least 1 characters, got ${[...x].length}`); return x })(o["handle"], `${p}.handle`),
  }
}

export function encodeDirectConversationRequest(v: DirectConversationRequest): Record<string, unknown> {
  return compact({
    "handle": v.handle,
  })
}

// One person the caller may start a conversation with. Listed by `GET /users`, which
// returns active persons other than the caller; a bot and a deactivated account are
// never listed.
export interface RosterEntry {
  // The person's id; the same id their `User` record carries on `/sync`.
  id: Uuid
  // Display name as of this response.
  name: string
  // Two letters for the avatar tile, derived on the server by the same rule as
  // `User.initials`.
  initials?: string
  // The handle `POST /conversations/direct` and `POST /conversations` take to name this
  // person. Every signed-in person can read every listed handle; that is deliberate
  // (CANT-253 ruling 1) and is why this type exists apart from `User`, which carries
  // none.
  handle: string
}

export function decodeRosterEntry(v: unknown, p = "RosterEntry"): RosterEntry {
  const o = asObj(v, p)
  return {
    id: o["id"] === undefined || o["id"] === null ? bad(`${p}.id`, 'required field is missing') : asUuid(o["id"], `${p}.id`),
    name: o["name"] === undefined || o["name"] === null ? bad(`${p}.name`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `name must be at least 1 characters, got ${[...x].length}`); return x })(o["name"], `${p}.name`),
    initials: o["initials"] === undefined || o["initials"] === null ? undefined : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `initials must be at least 1 characters, got ${[...x].length}`); if ([...x].length > 2) bad(p, `initials must be at most 2 characters, got ${[...x].length}`); return x })(o["initials"], `${p}.initials`),
    handle: o["handle"] === undefined || o["handle"] === null ? bad(`${p}.handle`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `handle must be at least 1 characters, got ${[...x].length}`); return x })(o["handle"], `${p}.handle`),
  }
}

export function encodeRosterEntry(v: RosterEntry): Record<string, unknown> {
  return compact({
    "id": v.id,
    "name": v.name,
    "initials": v.initials === undefined ? undefined : v.initials,
    "handle": v.handle,
  })
}

// `GET /users`: every active person other than the caller, ordered by display name and
// then id. Unpaged: its size is bounded by the number of accounts, which is a small
// trusted group.
export interface RosterResponse {
  users: RosterEntry[]
}

export function decodeRosterResponse(v: unknown, p = "RosterResponse"): RosterResponse {
  const o = asObj(v, p)
  return {
    users: o["users"] === undefined || o["users"] === null ? bad(`${p}.users`, 'required field is missing') : asArray(o["users"], `${p}.users`).map((x, i) => decodeRosterEntry(x, `${p}.users[${i}]`)),
  }
}

export function encodeRosterResponse(v: RosterResponse): Record<string, unknown> {
  return compact({
    "users": v.users.map((x) => encodeRosterEntry(x)),
  })
}

// `POST /conversations`: create a group conversation containing the caller and the
// named members, atomically, and return the `Conversation` as the caller would see it
// on `/sync` (201). Membership is fixed at creation; nothing adds or removes a member
// afterwards. The caller is a member without being listed.
export interface CreateGroupRequest {
  // The room's name: 1 to 80 characters after trimming surrounding whitespace. Not
  // unique; two rooms may share a name.
  name: string
  // The handles of the other members: 1 to 49 entries, no duplicates, none the caller's
  // own and none a bot. A handle that names nobody or a deactivated account refuses the
  // whole request with `conversation_not_found` and creates nothing; any other violation
  // is a 400.
  memberHandles: string[]
  // Optional. A client-minted id for this create. A replay of the same `request_id` by
  // the same caller returns the room the first request made (200) instead of making a
  // second.
  requestId?: Uuid
}

export function decodeCreateGroupRequest(v: unknown, p = "CreateGroupRequest"): CreateGroupRequest {
  const o = asObj(v, p)
  return {
    name: o["name"] === undefined || o["name"] === null ? bad(`${p}.name`, 'required field is missing') : ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `name must be at least 1 characters, got ${[...x].length}`); if ([...x].length > 80) bad(p, `name must be at most 80 characters, got ${[...x].length}`); return x })(o["name"], `${p}.name`),
    memberHandles: o["member_handles"] === undefined || o["member_handles"] === null ? bad(`${p}.member_handles`, 'required field is missing') : asArray(o["member_handles"], `${p}.member_handles`, 1, 49).map((x, i) => ((v: unknown, p: string): string => { const x = asStr(v, p); if ([...x].length < 1) bad(p, `member_handles must be at least 1 characters, got ${[...x].length}`); return x })(x, `${p}.member_handles[${i}]`)),
    requestId: o["request_id"] === undefined || o["request_id"] === null ? undefined : asUuid(o["request_id"], `${p}.request_id`),
  }
}

export function encodeCreateGroupRequest(v: CreateGroupRequest): Record<string, unknown> {
  return compact({
    "name": v.name,
    "member_handles": v.memberHandles.map((x) => x),
    "request_id": v.requestId === undefined ? undefined : v.requestId,
  })
}

// Tagged union on `kind`. Decoders MUST ignore an attachment whose `kind` they do not
// know rather than failing the whole message — a client that hard-errors on an unknown
// attachment type cannot be shipped ahead of a server that adds one.
export type Attachment = VoiceAttachment | ImageAttachment | LinkAttachment

// Decode a Attachment. Returns null for an unrecognised "kind", which callers MUST
// treat as "ignore this frame and carry on" rather than as an error — that is what
// lets the server ship a new frame type before every client understands it.
export function decodeAttachment(v: unknown, p = "Attachment"): Attachment | null {
  const o = asObj(v, p)
  switch (o["kind"]) {
    case "voice": return decodeVoiceAttachment(o, p)
    case "image": return decodeImageAttachment(o, p)
    case "link": return decodeLinkAttachment(o, p)
    default: return null
  }
}

export function encodeAttachment(v: Attachment): Record<string, unknown> {
  switch (v.kind) {
    case "voice": return encodeVoiceAttachment(v as VoiceAttachment)
    case "image": return encodeImageAttachment(v as ImageAttachment)
    case "link": return encodeLinkAttachment(v as LinkAttachment)
  }
}

// Anything a client may send over the socket. One JSON object per WebSocket text
// frame; never batched, never binary.
export type ClientFrame = ClientHello | Ping | Pong | ClientSend | ClientRead | ClientTyping

// Decode a ClientFrame. Returns null for an unrecognised "type", which callers MUST
// treat as "ignore this frame and carry on" rather than as an error — that is what
// lets the server ship a new frame type before every client understands it.
export function decodeClientFrame(v: unknown, p = "ClientFrame"): ClientFrame | null {
  const o = asObj(v, p)
  switch (o["type"]) {
    case "hello": return decodeClientHello(o, p)
    case "ping": return decodePing(o, p)
    case "pong": return decodePong(o, p)
    case "send": return decodeClientSend(o, p)
    case "read": return decodeClientRead(o, p)
    case "typing": return decodeClientTyping(o, p)
    default: return null
  }
}

export function encodeClientFrame(v: ClientFrame): Record<string, unknown> {
  switch (v.type) {
    case "hello": return encodeClientHello(v as ClientHello)
    case "ping": return encodePing(v as Ping)
    case "pong": return encodePong(v as Pong)
    case "send": return encodeClientSend(v as ClientSend)
    case "read": return encodeClientRead(v as ClientRead)
    case "typing": return encodeClientTyping(v as ClientTyping)
  }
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
export type ServerFrame = ServerReady | Ping | Pong | ServerAck | ServerConversationFrame | ServerUserFrame | ServerMessageFrame | ServerReceipt | ServerTyping | ServerError | ServerResyncRequired

// Decode a ServerFrame. Returns null for an unrecognised "type", which callers MUST
// treat as "ignore this frame and carry on" rather than as an error — that is what
// lets the server ship a new frame type before every client understands it.
export function decodeServerFrame(v: unknown, p = "ServerFrame"): ServerFrame | null {
  const o = asObj(v, p)
  switch (o["type"]) {
    case "ready": return decodeServerReady(o, p)
    case "ping": return decodePing(o, p)
    case "pong": return decodePong(o, p)
    case "ack": return decodeServerAck(o, p)
    case "conversation": return decodeServerConversationFrame(o, p)
    case "user": return decodeServerUserFrame(o, p)
    case "message": return decodeServerMessageFrame(o, p)
    case "receipt": return decodeServerReceipt(o, p)
    case "typing": return decodeServerTyping(o, p)
    case "error": return decodeServerError(o, p)
    case "resync_required": return decodeServerResyncRequired(o, p)
    default: return null
  }
}

export function encodeServerFrame(v: ServerFrame): Record<string, unknown> {
  switch (v.type) {
    case "ready": return encodeServerReady(v as ServerReady)
    case "ping": return encodePing(v as Ping)
    case "pong": return encodePong(v as Pong)
    case "ack": return encodeServerAck(v as ServerAck)
    case "conversation": return encodeServerConversationFrame(v as ServerConversationFrame)
    case "user": return encodeServerUserFrame(v as ServerUserFrame)
    case "message": return encodeServerMessageFrame(v as ServerMessageFrame)
    case "receipt": return encodeServerReceipt(v as ServerReceipt)
    case "typing": return encodeServerTyping(v as ServerTyping)
    case "error": return encodeServerError(v as ServerError)
    case "resync_required": return encodeServerResyncRequired(v as ServerResyncRequired)
  }
}

export interface WireCodec {
  decode(v: unknown): unknown
  encode(v: unknown): unknown
}

export const codecs: Record<string, WireCodec> = {
  User: { decode: (v) => decodeUser(v), encode: (v) => encodeUser(v as User) },
  TranscriptSegment: { decode: (v) => decodeTranscriptSegment(v), encode: (v) => encodeTranscriptSegment(v as TranscriptSegment) },
  Transcript: { decode: (v) => decodeTranscript(v), encode: (v) => encodeTranscript(v as Transcript) },
  VoiceAttachment: { decode: (v) => decodeVoiceAttachment(v), encode: (v) => encodeVoiceAttachment(v as VoiceAttachment) },
  ImageAttachment: { decode: (v) => decodeImageAttachment(v), encode: (v) => encodeImageAttachment(v as ImageAttachment) },
  LinkAttachment: { decode: (v) => decodeLinkAttachment(v), encode: (v) => encodeLinkAttachment(v as LinkAttachment) },
  Attachment: { decode: (v) => decodeAttachment(v), encode: (v) => encodeAttachment(v as Attachment) },
  ReplyRef: { decode: (v) => decodeReplyRef(v), encode: (v) => encodeReplyRef(v as ReplyRef) },
  Message: { decode: (v) => decodeMessage(v), encode: (v) => encodeMessage(v as Message) },
  Conversation: { decode: (v) => decodeConversation(v), encode: (v) => encodeConversation(v as Conversation) },
  ClientHello: { decode: (v) => decodeClientHello(v), encode: (v) => encodeClientHello(v as ClientHello) },
  ServerReady: { decode: (v) => decodeServerReady(v), encode: (v) => encodeServerReady(v as ServerReady) },
  Ping: { decode: (v) => decodePing(v), encode: (v) => encodePing(v as Ping) },
  Pong: { decode: (v) => decodePong(v), encode: (v) => encodePong(v as Pong) },
  OutboundAttachment: { decode: (v) => decodeOutboundAttachment(v), encode: (v) => encodeOutboundAttachment(v as OutboundAttachment) },
  LinkPreviewRequest: { decode: (v) => decodeLinkPreviewRequest(v), encode: (v) => encodeLinkPreviewRequest(v as LinkPreviewRequest) },
  LinkPreviewResponse: { decode: (v) => decodeLinkPreviewResponse(v), encode: (v) => encodeLinkPreviewResponse(v as LinkPreviewResponse) },
  ClientSend: { decode: (v) => decodeClientSend(v), encode: (v) => encodeClientSend(v as ClientSend) },
  ServerAck: { decode: (v) => decodeServerAck(v), encode: (v) => encodeServerAck(v as ServerAck) },
  ServerConversationFrame: { decode: (v) => decodeServerConversationFrame(v), encode: (v) => encodeServerConversationFrame(v as ServerConversationFrame) },
  ServerUserFrame: { decode: (v) => decodeServerUserFrame(v), encode: (v) => encodeServerUserFrame(v as ServerUserFrame) },
  ServerMessageFrame: { decode: (v) => decodeServerMessageFrame(v), encode: (v) => encodeServerMessageFrame(v as ServerMessageFrame) },
  ServerReceipt: { decode: (v) => decodeServerReceipt(v), encode: (v) => encodeServerReceipt(v as ServerReceipt) },
  ClientRead: { decode: (v) => decodeClientRead(v), encode: (v) => encodeClientRead(v as ClientRead) },
  ClientTyping: { decode: (v) => decodeClientTyping(v), encode: (v) => encodeClientTyping(v as ClientTyping) },
  ServerTyping: { decode: (v) => decodeServerTyping(v), encode: (v) => encodeServerTyping(v as ServerTyping) },
  ServerError: { decode: (v) => decodeServerError(v), encode: (v) => encodeServerError(v as ServerError) },
  ServerResyncRequired: { decode: (v) => decodeServerResyncRequired(v), encode: (v) => encodeServerResyncRequired(v as ServerResyncRequired) },
  ClientFrame: { decode: (v) => decodeClientFrame(v), encode: (v) => encodeClientFrame(v as ClientFrame) },
  ServerFrame: { decode: (v) => decodeServerFrame(v), encode: (v) => encodeServerFrame(v as ServerFrame) },
  SyncResponse: { decode: (v) => decodeSyncResponse(v), encode: (v) => encodeSyncResponse(v as SyncResponse) },
  EnrollRequest: { decode: (v) => decodeEnrollRequest(v), encode: (v) => encodeEnrollRequest(v as EnrollRequest) },
  EnrollResponse: { decode: (v) => decodeEnrollResponse(v), encode: (v) => encodeEnrollResponse(v as EnrollResponse) },
  RefreshRequest: { decode: (v) => decodeRefreshRequest(v), encode: (v) => encodeRefreshRequest(v as RefreshRequest) },
  RefreshResponse: { decode: (v) => decodeRefreshResponse(v), encode: (v) => encodeRefreshResponse(v as RefreshResponse) },
  Device: { decode: (v) => decodeDevice(v), encode: (v) => encodeDevice(v as Device) },
  DeviceListResponse: { decode: (v) => decodeDeviceListResponse(v), encode: (v) => encodeDeviceListResponse(v as DeviceListResponse) },
  DeviceEnrollmentResponse: { decode: (v) => decodeDeviceEnrollmentResponse(v), encode: (v) => encodeDeviceEnrollmentResponse(v as DeviceEnrollmentResponse) },
  DevicePatchRequest: { decode: (v) => decodeDevicePatchRequest(v), encode: (v) => encodeDevicePatchRequest(v as DevicePatchRequest) },
  DeviceRevokeOthersResponse: { decode: (v) => decodeDeviceRevokeOthersResponse(v), encode: (v) => encodeDeviceRevokeOthersResponse(v as DeviceRevokeOthersResponse) },
  ConversationMuteRequest: { decode: (v) => decodeConversationMuteRequest(v), encode: (v) => encodeConversationMuteRequest(v as ConversationMuteRequest) },
  PushTokenRequest: { decode: (v) => decodePushTokenRequest(v), encode: (v) => encodePushTokenRequest(v as PushTokenRequest) },
  MessageSendRequest: { decode: (v) => decodeMessageSendRequest(v), encode: (v) => encodeMessageSendRequest(v as MessageSendRequest) },
  DirectConversationRequest: { decode: (v) => decodeDirectConversationRequest(v), encode: (v) => encodeDirectConversationRequest(v as DirectConversationRequest) },
  RosterEntry: { decode: (v) => decodeRosterEntry(v), encode: (v) => encodeRosterEntry(v as RosterEntry) },
  RosterResponse: { decode: (v) => decodeRosterResponse(v), encode: (v) => encodeRosterResponse(v as RosterResponse) },
  CreateGroupRequest: { decode: (v) => decodeCreateGroupRequest(v), encode: (v) => encodeCreateGroupRequest(v as CreateGroupRequest) },
}

