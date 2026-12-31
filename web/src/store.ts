/* Client state.
 *
 * Deliberately not Pinia — one reactive object and a handful of actions is the
 * whole surface, and the dependency list stays at `vue`.
 *
 * The shape here is the shape the sync protocol implies: messages are an
 * append-only log keyed by a per-conversation `seq`, sends carry an
 * idempotency key, and nothing is ever mutated in place except a message's
 * own delivery state.
 *
 * EVERY RECORD IN HERE CAME FROM A SERVER (CANT-39). `state.messages`,
 * `conversations` and `users` are the transport's journal, projected by
 * CANT-35's `project`/`projectApplied` — there is no fixture corpus behind
 * them any more, and before a device is enrolled they are simply empty.
 *
 * WHAT YOU HAVE WRITTEN AND THE SERVER HAS NOT YET STORED IS NOT IN HERE.
 * `state.messages` holds server records only; an unacked send lives in the
 * outbox (`@/outbox`, CANT-36), in its own IndexedDB database, and is rendered
 * as a tail after the log rather than placed in it — it has no `seq` of its
 * own to be placed by. Nothing here moves a send to `sent` except an ack.
 */

import { computed, reactive, ref, shallowRef } from 'vue'
import type { Conversation, LinkAttachment, ReplyRef, User, Uuid, VoiceAttachment } from '@/wire/generated'
import {
  isOutboxMessage,
  type ConnectionInfo,
  type Message,
  type OutboxMessage,
  type RenderedMessage,
} from '@/client-types'
import { requestSelfConversation } from '@/account'
import { webClientVersion } from '@/build-info'
import { createEnsureSelf } from '@/ensure-self'
import { createUploader } from '@/upload'
import { countWords } from '@/lib/format'
import { ReadMarks, unreadMessages, type NewRule } from '@/readmark'
import { keepPoint, lifetime, type Place, type Proposal, type ReturnPoint } from '@/returnpoint'
import { ONE_IMAGE_MESSAGE, dragCarriesFiles, precheckImage } from '@/attach'
import {
  PREVIEW_GRACE_MS,
  PREVIEW_IDLE_MS,
  createLinkPreviewClient,
  detectLink,
  looksComplete,
  type LinkPreviewClient,
} from '@/linkpreview'
import { RECORDER_MESSAGES, RecorderRefused, shippedRecorder, type Capture, type Recorder } from '@/recorder'
import {
  BroadcastOutboxChannel,
  ComposeRefused,
  IdbOutboxStore,
  InProcessLockHub,
  MemoryOutboxStore,
  Outbox,
  TransportOutbox,
  WebLockDrainLock,
  project,
  type OutboxOptions,
  type OutboxStore,
  type OutboxView,
  type Uploader,
} from '@/outbox'
import {
  EMPTY_PROJECTION,
  connectionInfo,
  consoleLogger,
  createRefreshingCredential,
  createTransport,
  edgeAwareFetch,
  heldCredential,
  project as projectJournal,
  projectApplied,
  type CredentialStore,
  type EdgePage,
  type Journal,
  type Lock,
  type Logger,
  type Projection,
  type Transport,
  type TransportStatus,
  type WebSocketCtor,
} from '@/transport'

export type View = 'thread' | 'search' | 'account' | 'new'
export type Theme = 'dark' | 'light'

interface Playback {
  messageId: string | null
  /** 0–1 through the clip. */
  progress: number
  rate: number
  playing: boolean
}

interface Composer {
  draft: string
  replyToId: string | null
  recording: boolean
  recordingSec: number
  /** The ONE image chosen with ATTACH and not yet sent (CANT-314). Held here,
   *  not in the outbox, until SEND composes it: choosing another replaces it,
   *  because the composer holds at most one picked image per message. */
  attachment: PickedImage | null
  /** Why the last pick, send or recording was refused, shown inline in the
   *  meta color (red stays for failure alone). Cleared by the next accepted
   *  pick, send or take. */
  attachError: string | null
  /** What the open zone's refusal line says about the file, beside the message
   *  (CANT-354). It names the message it belongs to, so a different refusal
   *  from anywhere else never shows under a stale file name. Untrusted text. */
  attachRefusal: AttachRefusal | null
  /** The in-composer drop zone is open (CANT-354). Client-local view state. */
  attachOpen: boolean
  /** The link preview for the draft's first URL (CANT-323). Client-local, the
   *  same category as `sending` and `queued`: the server has no opinion on it. */
  preview: ComposerPreview
}

/** The file half of a zone refusal: a name (null for a refusal of several) and
 *  a short tag (the extension, the size, or the count). */
export interface AttachRefusal {
  message: string
  name: string | null
  tag: string | null
}

/** `idle` is "nothing asked yet" (a request may be scheduled), `loading` a
 *  request in flight, `ready` a card with its single-use handle, `none` no
 *  card for any reason (never says which), `dismissed` the sender's no. */
export type PreviewState = 'idle' | 'loading' | 'ready' | 'none' | 'dismissed'

export interface ComposerPreview {
  state: PreviewState
  /** The URL this state is about. */
  url: string | null
  uploadId: Uuid | null
  card: LinkAttachment | null
}

const emptyPreview = (): ComposerPreview => ({ state: 'idle', url: null, uploadId: null, card: null })

export interface PickedImage {
  blob: Blob
  filename?: string
}

const state = reactive({
  /** The enrolled account's user id; '' until a credential has been read. */
  me: '',
  users: {} as Record<string, User>,
  conversations: [] as Conversation[],
  messages: [] as Message[],

  /** The origin the session talks to — `startSession`'s `baseUrl`, which is
   *  `location.origin` in a browser. '' until a session has started, and kept
   *  when one ends, like everything else it put on screen. The thread
   *  header's transport word is derived from this and from nothing else. */
  origin: '',

  /** '' until the first projection names a conversation to open on. */
  activeId: '',
  /** A conversation this device has just been told exists (CANT-270) and has
   *  not yet received through the journal. Opened the moment its record
   *  lands; '' when nothing is waiting. */
  pendingOpenId: '',
  view: 'thread' as View,
  theme: 'dark' as Theme,

  /** SEEDED `connecting`, NOT `reconnecting` (CANT-303): until the transport
   *  reports, nothing has been lost, and the banner draws nothing for it.
   *  `connectionInfo` over the live transport's status — it fills only what
   *  it knows, so `synced`/`total`/`roomsPending` are absent, not 0, whenever
   *  there is no number to show. */
  connection: { state: 'connecting' } as ConnectionInfo,

  composer: {
    draft: '',
    replyToId: null,
    recording: false,
    recordingSec: 0,
    attachment: null,
    attachError: null,
    attachRefusal: null,
    attachOpen: false,
    preview: emptyPreview(),
  } as Composer,

  playback: {
    messageId: null,
    progress: 0,
    rate: 1,
    playing: false,
  } as Playback,

  /** Expansion is per-message and remembered per device, not synced. */
  expandedTranscripts: new Set<string>(),

  /** Whether the thread pane is rendered, as `Thread.vue` last measured it:
   *  not replaced by the rail, account, search or a new conversation. */
  threadShown: false,

  /** Who is typing, per conversation, in the order they started — the
   *  server's `typing` frame, verbatim (the order is normative). */
  typing: {} as Record<string, string[]>,

  query: '',
  /** The message a search result or reply stub jumped to; drives the wash. */
  arrivedAt: null as string | null,
  /** A jump the thread has yet to scroll to (CANT-481). The thread takes it
   *  once; `arrivedAt` is the wash, which lasts longer. */
  landing: null as string | null,
  /** CANT-483: the way back after a jump. Held apart from the wash, which is
   *  four seconds; this lasts until `lifetime` ends it. */
  returnPoint: null as ReturnPoint | null,
  /** The message that draws its head even mid-group, so the control has a
   *  place above 900px. Stays after the point is gone, until the thread next
   *  mounts or a later jump moves the pane. */
  headRow: null as string | null,
  /** What the jump in flight proposes to come back to; `landed` settles it. */
  proposal: null as Proposal | null,
})

/* ── derived ───────────────────────────────────────────────────────────── */

const messagesFor = (conversationId: string) =>
  state.messages
    .filter((m) => m.conversationId === conversationId)
    .sort((a, b) => a.seq - b.seq)

/** Undefined until a server has named a conversation — App renders the
 *  thread pane only once there is one. */
export const activeConversation = computed<Conversation | undefined>(() =>
  state.conversations.find((c) => c.id === state.activeId),
)

export const activeMessages = computed(() => messagesFor(state.activeId))

/* ── the outbox, as rendered ───────────────────────────────────────────── */

/** The outbox's last emitted view. Replaced wholesale on every change. */
const outboxView = shallowRef<OutboxView>({ items: [], persist: 'unknown' })

/** Every entry of the enrolled account, projected, in `order`. */
export const outboxMessages = computed<OutboxMessage[]>(() => outboxView.value.items.map(project))

/** Acked entries sit in the log at the SERVER's seq, in the ack's
 *  conversation, until their record replaces them. */
const ackedFor = (conversationId: string) =>
  outboxMessages.value.filter((m) => m.seq !== undefined && m.conversationId === conversationId)

/** The tail: unacked entries, after the log, in `order`. */
const tailFor = (conversationId: string) =>
  outboxMessages.value.filter((m) => m.seq === undefined && m.conversationId === conversationId)

/** The thread's log — server records plus acked entries, by seq. The unread
 *  rules never read this; they read `messagesFor`. */
export const activeLog = computed<RenderedMessage[]>(() =>
  [...activeMessages.value, ...ackedFor(state.activeId)].sort((a, b) => a.seq! - b.seq!),
)

export const activeTail = computed(() => tailFor(state.activeId))

/**
 * §9 of the decision record: while the browser has not granted persistence
 * and this thread holds an unsent entry, its tail says so — one standing
 * line, never a toast. A QUEUED row implies the message will go out, and the
 * client must not imply more durability than the browser has granted.
 */
export const persistNotice = computed(() =>
  outboxView.value.persist === 'refused' &&
  outboxMessages.value.some(
    (m) => m.conversationId === state.activeId && (m.state === 'queued' || m.state === 'sending' || m.state === 'failed'),
  )
    ? 'Unsent messages are kept in this browser, which may clear them if storage runs low.'
    : null,
)

/**
 * The rail's last item: the newer of the conversation's last server record
 * and its newest unsettled outbox entry, so a send moves the preview, the
 * marker and the room's position the moment it is composed — offline
 * included. An unacked entry is dated by `composedAt`, the device clock, for
 * this local ordering only; an acked one by `ack.at`.
 */
export const lastMessageOf = (conversationId: string): RenderedMessage | undefined => {
  const list = messagesFor(conversationId)
  const record: RenderedMessage | undefined = list[list.length - 1]
  const entries = outboxMessages.value.filter((m) => m.conversationId === conversationId)
  const entry = entries[entries.length - 1]
  if (!entry) return record
  if (!record) return entry
  return entry.at >= record.at ? entry : record
}

/**
 * A conversation with only yourself (CANT-254): the wire's `self` kind. The
 * server keeps the one fact this stands on, that it has exactly one member.
 */
export const isSelf = (c: Conversation): boolean => c.kind === 'self'

/**
 * Rooms above DMs, both in one column with the same row anatomy.
 *
 * A ROOM IS EVERYTHING THAT IS NOT A DIRECT OR A SELF, which is CANT-74's
 * policy for a kind this build does not know: the `unknown` sentinel (what a
 * build without `self` decodes it to) renders as a group. It used to be
 * `kind === 'group'`, which dropped an unknown kind from the rail altogether.
 */
export const rooms = computed(() =>
  byRecency(state.conversations.filter((c) => c.kind !== 'direct' && !isSelf(c))),
)

/**
 * The DIRECT section: the self conversation first, then the directs by
 * recency (CANT-254 ruling 1, A). `Notes` is pinned rather than ordered by its
 * last message, so it is where you left it however busy a direct is; it is
 * counted in the section like any other row.
 */
export const directs = computed(() => [
  ...state.conversations.filter(isSelf),
  ...byRecency(state.conversations.filter((c) => c.kind === 'direct')),
])

/**
 * The other party in a direct conversation, by identity rather than guess
 * (CANT-141). `Conversation.otherMemberId` is what the wire actually carries
 * for this — added because the two guesses this function used to make were
 * both wrong in reachable cases: a direct in which only `state.me` has ever
 * spoken has no foreign author to find, and a display-name match breaks on
 * two people sharing a name, on a bot named after a person, and on a rename
 * (a held `Conversation.name` is not re-emitted when the other member's own
 * name changes; their `User` record is). Neither guess is missed: this is a
 * lookup, not a fallback chain.
 */
export function otherMember(c: Conversation): User | undefined {
  if (c.kind !== 'direct' || !c.otherMemberId) return undefined
  return state.users[c.otherMemberId]
}

/**
 * What a direct is titled: the other member's LIVE name when it is known,
 * `Conversation.name` only as the fallback for the one case it is not yet
 * (a `User` record not yet held — the wire's own description of
 * `other_member_id` names this). For a group, `otherMember` returns
 * `undefined` and this is just `c.name`, unconditionally.
 *
 * ONE HELPER FOR EVERY SITE THAT NAMES A DIRECT, so "titled by the identity,
 * not the stale string" is one fact rather than five copies of the same
 * expression that could each be missed: `Thread.vue`'s header and the
 * placeholder it hands `Composer`, `ConversationRow.vue`'s rail label,
 * `SearchView.vue`'s hit label, and this file's own pending-voice search
 * fallback below.
 */
export function conversationTitle(c: Conversation): string {
  return otherMember(c)?.name ?? c.name
}

function byRecency(list: Conversation[]): Conversation[] {
  return [...list].sort((a, b) => {
    const la = lastMessageOf(a.id)?.at ?? ''
    const lb = lastMessageOf(b.id)?.at ?? ''
    return lb.localeCompare(la)
  })
}

/* ── read positions (CANT-454) ──────────────────────────────────────────── */

/** `ReadMarks` keeps plain maps; this moves whenever a badge or a rule may
 *  have, so what draws them recomputes. */
const readTick = ref(0)

/** The rule itself is `@/readmark` over schema/vectors/read-mark.json; this is
 *  what it is wired to here. `live` is null before a session and after one. */
const readMarks = new ReadMarks({
  held: (conversationId) => ({
    record: state.conversations.find((c) => c.id === conversationId),
    messages: state.messages.filter((m) => m.conversationId === conversationId),
    me: state.me,
  }),
  link: () => live?.transport.status() ?? { ready: false, caughtUp: false, tokenRefused: false },
  catchUp: () => live?.transport.catchUp(),
  send: (conversationId, upToSeq) => {
    if (!live) return
    live.logger.info('read', { conversation_id: conversationId, up_to_seq: upToSeq })
    live.transport.read({ type: 'read', conversationId, upToSeq })
  },
  now: () => Date.now(),
  setTimeout: (fn, ms) => globalThis.setTimeout(fn, ms),
  clearTimeout: (h) => globalThis.clearTimeout(h as ReturnType<typeof globalThis.setTimeout>),
  changed: () => readTick.value++,
})

/* The screen seam: `Thread.vue` feeds it from the DOM, a test drives it. */

export function setThreadShown(shown: boolean) {
  state.threadShown = shown
  readMarks.setShown(shown)
}

/** The document is visible and focused. */
export function setThreadFront(front: boolean) {
  readMarks.setFront(front)
}

/** The server messages of `conversationId` whose bottom edge is on screen. */
export function reportVisible(conversationId: string, seqs: readonly number[]) {
  readMarks.setVisible(conversationId, seqs)
}

/**
 * How many messages in this conversation the server's record leaves unread.
 *
 * Own messages never count: you cannot have an unread message you sent. The
 * canvas makes this concrete — its thread shows "3 NEW" above a run of five
 * messages, three of them from other people.
 */
export function newCount(c: Conversation): number {
  return unreadMessages({ record: c, messages: messagesFor(c.id), me: state.me }).length
}

/** The badge: the same count, less what this tab has marked read. */
export function unreadCount(c: Conversation): number {
  void readTick.value
  return readMarks.badge(c.id)
}

/** The rail row's badge: none on the open row while its thread is displayed,
 *  as the canvas draws it. */
export function railBadge(c: Conversation): number {
  return c.id === state.activeId && state.threadShown ? 0 : unreadCount(c)
}

/** The open thread's "N NEW" rule, held for the visit. */
export const threadRule = computed<NewRule | null>(() => {
  void readTick.value
  const rule = readMarks.rule(state.activeId)
  return rule && { ...rule }
})

/** CANT-483, ruling 4: the first message of the open conversation the badge
 *  would count, which a thread opened by a jump starts its "reached" just
 *  before. Undefined when nothing from others is unread. */
export function firstUnreadBelow(conversationId: string): number | undefined {
  return readMarks.firstUnreadSeq(conversationId)
}

export const user = (id: string) => state.users[id]

export const isMine = (m: RenderedMessage) => m.authorId === state.me

export const messageById = (id: string) => state.messages.find((m) => m.id === id)

export const voiceOf = (m: RenderedMessage | undefined): VoiceAttachment | undefined =>
  m?.attachments?.find((a): a is VoiceAttachment => a.kind === 'voice')

/** A transcript's text, held only once it is ready — the one place the state
 *  is consulted, so no surface quotes text the strip says is not there. A
 *  failed or unknown transcript has none whatever the record carries, which
 *  is the Flutter app's rule too (`app/lib/store/app_store.dart`, CANT-227). */
export const transcriptText = (v: VoiceAttachment | undefined): string | undefined =>
  v?.transcript.state === 'ready' ? v.transcript.text : undefined

/** Transcript word count, derived rather than stored — "EXPAND · 96 W" has to
 *  agree with the text actually on screen. */
export const transcriptWords = (v: VoiceAttachment): number => {
  const text = transcriptText(v)
  return text ? countWords(text) : 0
}

/** What the strip reads for a `ready` transcript with no words in it (CANT-236
 *  ruling 0, A). The Flutter app's `noSpeechLabel`, character for character:
 *  `no-speech.test.ts` reads it out of `app/lib/thread.dart`. */
export const NO_SPEECH_LABEL = 'NO SPEECH'

/** What a reply stub reads when its loaded source's transcript `failed` and the
 *  server's preview is empty (CANT-283). The strip's `NO TRANSCRIPT`, lowercased
 *  as `no speech` is in the stub. */
export const REPLY_NO_TRANSCRIPT_LABEL = 'no transcript'

/** What a reply stub reads for a voice source whose text would otherwise be
 *  empty and whose state it cannot read (not loaded, or a state this build does
 *  not know). True of the source and claims nothing about a transcript. */
export const REPLY_VOICE_NOTE_LABEL = 'voice note'

/** A finished job that found nothing to write down: `ready`, and the count
 *  `EXPAND · N W` would print is zero. Decided by that count and by nothing
 *  stored, so the strip and the count cannot disagree (Invariant 3). */
export const isSilent = (v: VoiceAttachment | undefined): boolean => {
  const text = transcriptText(v)
  return text !== undefined && countWords(text) === 0
}

/* ── the open conversation, in the URL (CANT-369) ───────────────────────── */

/** `#/c/<uuid>`: the conversation a tab has open, so a reload keeps it, each
 *  tab keeps its own, and a link opens the right thread. */
const OPEN_HASH = /^#\/c\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i

/** What the URL asked for, read at call time and guarded: the smoke SSRs this
 *  module where there is no `location`. */
export function openIdFromLocation(): string {
  if (typeof location === 'undefined') return ''
  return OPEN_HASH.exec(location.hash)?.[1]?.toLowerCase() ?? ''
}

/** The id the URL named at load, held until a session has the list to check it
 *  against. `showProjection` consumes it; any choice by the reader drops it. */
let restoreId = openIdFromLocation()

/** Read the URL again. The page reads it once, at load; a test that stands up a
 *  `location` after the module is loaded calls this instead of reloading it. */
export function restoreOpenFromUrl() {
  restoreId = openIdFromLocation()
}

/** Mirror the open conversation into the URL with `replaceState`, so a switch
 *  never adds a history entry and Back is not spammed. While a
 *  restore is pending the hash is left alone: the list may not have landed, and
 *  a fallback pick must not overwrite the id the URL carried. */
function writeOpenHash(id: string) {
  if (typeof history === 'undefined' || typeof location === 'undefined') return
  if (restoreId) return
  const next = id ? `#/c/${id}` : ''
  if (location.hash === next || (!next && !location.hash)) return
  history.replaceState(history.state, '', location.pathname + location.search + next)
}

/** What `Thread.vue` offers while it is mounted: where the reader is, and a
 *  way to put them back. The store holds the rules, the pane holds the pixels. */
export interface ThreadPane {
  place(): Place | null
  restore(place: Place): void
}

let pane: ThreadPane | null = null
/** The place the thread had when it unmounted for search or the account view,
 *  which is where the reader still is when a hit in this conversation is chosen. */
let leftPlace: { conversationId: string; place: Place | null } | null = null

/** Every write to `activeId` goes through here, so the URL cannot disagree. */
function setActive(id: string) {
  if (id !== state.activeId) {
    // Another conversation chosen ends the way back (CANT-483).
    state.returnPoint = lifetime(state.returnPoint, 'conversation-chosen')
    state.headRow = null
    state.proposal = null
    leftPlace = null
  }
  state.activeId = id
  // A visit lasts until another conversation is chosen.
  if (id) readMarks.open(id)
  else readMarks.leave()
  writeOpenHash(id)
}

/* ── actions ───────────────────────────────────────────────────────────── */

export function select(id: string) {
  // Going somewhere else abandons a conversation still on its way: it must
  // not pull the reader out of what they chose when it lands.
  if (state.pendingOpenId && state.pendingOpenId !== id) state.pendingOpenId = ''
  restoreId = ''
  setActive(id)
  state.view = 'thread'
  state.composer.replyToId = null
}

export function setTheme(theme: Theme) {
  state.theme = theme
  document.documentElement.dataset.theme = theme
}

export function toggleTranscript(messageId: string) {
  if (state.expandedTranscripts.has(messageId)) {
    state.expandedTranscripts.delete(messageId)
  } else {
    state.expandedTranscripts.add(messageId)
  }
}

export function isExpanded(messageId: string) {
  return state.expandedTranscripts.has(messageId)
}

export function replyTo(messageId: string | null) {
  state.composer.replyToId = messageId
}

/* ── typing ────────────────────────────────────────────────────────────── */

export function typingIn(conversationId: string): string[] {
  return state.typing[conversationId] ?? []
}

/**
 * Deliberate call 10a's naming rule, and it is a rule rather than a string:
 * one person is a first name, two or three are comma-separated in the order
 * they started, four or more are "Several people" — because past three the
 * list churns faster than it can be read. It lives here rather than in the
 * component so the Flutter client can be held to the same three cases.
 */
export function typingLabel(conversationId: string): string | null {
  const ids = typingIn(conversationId)
  if (ids.length === 0) return null
  if (ids.length >= 4) return 'Several people'
  return ids.map((id) => user(id)?.name.split(' ')[0]).join(', ')
}

/** CANT-31 §6: a terminal client drains nothing, so nothing is created as
 *  `queued` while it is one (Invariant 3; CANT-35 criterion 30). The draft
 *  stays in the box, which is the honest place for it. What the outbox
 *  already holds stays there too — a terminal state never deletes it. */
const cannotSend = () => state.connection.state === 'terminal'

/**
 * Compose into the outbox. Resolves with the entry's clientId.
 *
 * THE DRAFT IS TAKEN BEFORE THE FIRST AWAIT. The entry renders only once its
 * strict write has committed, and a second `send()` inside that window — a
 * second Enter, a key-repeat, Enter plus SEND — must find nothing to send,
 * or the same text is authored twice under two clientIds, which no server
 * dedup can merge. If the write is refused, the text and the armed reply go
 * back where they were, unless something new has been typed since.
 */
export async function send(): Promise<string | undefined> {
  const text = state.composer.draft.trim()
  const attachment = state.composer.attachment
  if ((!text && !attachment) || cannotSend()) return undefined
  const draft = state.composer.draft
  const replyToId = state.composer.replyToId
  const conversationId = state.activeId
  // THE SEND NEVER WAITS ON A PREVIEW (CANT-308): whatever the state is right
  // now is what goes. A card that is `ready` rides with the message; one still
  // `loading` is abandoned and the message goes with none.
  const held = state.composer.preview
  const card = held.state === 'ready' && held.uploadId && held.card ? { uploadId: held.uploadId, card: held.card } : null
  const heldPreview = { ...held }
  abandonPreview()
  state.composer.preview = emptyPreview()
  state.composer.draft = ''
  state.composer.replyToId = null
  state.composer.attachment = null
  state.composer.attachError = null

  const source = replyToId ? messageById(replyToId) : undefined
  const replyPreview: ReplyRef | undefined = source
    ? { messageId: source.id, authorId: source.authorId, ...previewOf(source) }
    : undefined

  try {
    const outbox = await outboxReady
    const entry = await outbox.compose({
      conversationId,
      ...(text ? { text } : {}),
      ...(source ? { replyToMessageId: source.id, replyPreview } : {}),
      ...(attachment
        ? {
            attachments: [
              {
                kind: 'image' as const,
                blob: attachment.blob,
                ...(attachment.filename ? { filename: attachment.filename } : {}),
                upload: 'pending' as const,
              },
              ...(card ? [linkDraft(card)] : []),
            ],
          }
        : card
          ? { attachments: [linkDraft(card)] }
          : {}),
    })
    return entry.clientId
  } catch (e) {
    if (!state.composer.draft) {
      state.composer.draft = draft
      state.composer.replyToId = replyToId
    }
    if (attachment && !state.composer.attachment) state.composer.attachment = attachment
    if (!state.composer.preview.url) {
      if (heldPreview.state === 'ready' || heldPreview.state === 'dismissed') state.composer.preview = heldPreview
      else composerDraftChanged()
    }
    // The connection dropped between the click and the compose: the outbox
    // wrote nothing, and the person is told where they are looking.
    if (e instanceof ComposeRefused) {
      state.composer.attachError = e.message
      return undefined
    }
    throw e
  }
}

/** A card as an outbox attachment: born with its handle, holding no bytes. */
const linkDraft = (c: { uploadId: Uuid; card: LinkAttachment }) => ({
  kind: 'link' as const,
  blob: new Blob([]),
  uploadId: c.uploadId,
  // A plain copy: the composer's card is a reactive proxy, which neither
  // structuredClone nor IndexedDB will take.
  preview: { ...c.card },
  upload: 'uploaded' as const,
})

/* ── link previews (CANT-323) ──────────────────────────────────────────── */

let linkPreviews: LinkPreviewClient | null = null
let previewTimers: { setTimeout(fn: () => void, ms: number): unknown; clearTimeout(h: unknown): void } = {
  setTimeout: (fn, ms) => globalThis.setTimeout(fn, ms),
  clearTimeout: (h) => globalThis.clearTimeout(h as ReturnType<typeof globalThis.setTimeout>),
}
let previewIdleMs = PREVIEW_IDLE_MS
let previewTimer: unknown = null
/** Holds the `loading` state back for the grace period (CANT-399). */
let graceTimer: unknown = null
let previewAbort: AbortController | null = null
/** Bumped whenever the answer a request is waiting for stops mattering, so a
 *  late reply can never paint a card the draft has moved past. */
let previewSeq = 0
/** A `404` means this deployment has no previews: asked no more this session. */
let previewsUnavailable = false

/** Wire the preview call. `startSession` does this over the session's own
 *  credential; a test passes a scripted client and timers. */
export function configureLinkPreviews(
  client: LinkPreviewClient | null,
  opts: { timers?: typeof previewTimers; idleMs?: number } = {},
) {
  abandonPreview()
  state.composer.preview = emptyPreview()
  linkPreviews = client
  previewsUnavailable = false
  previewTimers = opts.timers ?? previewTimers
  previewIdleMs = opts.idleMs ?? PREVIEW_IDLE_MS
}

function clearGrace() {
  if (graceTimer !== null) previewTimers.clearTimeout(graceTimer)
  graceTimer = null
}

function abandonPreview() {
  previewSeq++
  if (previewTimer !== null) previewTimers.clearTimeout(previewTimer)
  previewTimer = null
  clearGrace()
  previewAbort?.abort()
  previewAbort = null
}

/**
 * The draft changed. Looks for the first URL; a new one is asked about once
 * the draft has been idle (about 600 ms), and a changed or removed one drops
 * whatever was held for the old. A dismissed preview is not asked again for
 * this draft. Called from the textarea's input; nothing awaits it.
 */
export function composerDraftChanged() {
  const p = state.composer.preview
  const url = detectLink(state.composer.draft)
  if (url === null) {
    if (p.state !== 'idle' || p.url !== null) {
      abandonPreview()
      state.composer.preview = emptyPreview()
    }
    return
  }
  if (p.state === 'dismissed' || p.url === url) return
  abandonPreview()
  state.composer.preview = { ...emptyPreview(), url }
  schedulePreview(url, previewIdleMs)
}

function schedulePreview(url: string, delay: number) {
  if (!looksComplete(url)) return
  const seq = previewSeq
  previewTimer = previewTimers.setTimeout(() => {
    previewTimer = null
    void askForPreview(url, seq)
  }, delay)
}

async function askForPreview(url: string, seq: number) {
  if (seq !== previewSeq) return
  if (!linkPreviews || previewsUnavailable) {
    state.composer.preview = { ...emptyPreview(), state: 'none', url }
    return
  }
  const ctl = new AbortController()
  previewAbort = ctl
  // The request is in flight now, but the chip is not drawn until it has been
  // for PREVIEW_GRACE_MS: until then the state stays `idle`, which draws nothing.
  state.composer.preview = { ...emptyPreview(), url }
  graceTimer = previewTimers.setTimeout(() => {
    graceTimer = null
    if (seq === previewSeq) state.composer.preview = { ...emptyPreview(), state: 'loading', url }
  }, PREVIEW_GRACE_MS)
  const result = await linkPreviews.preview(url, ctl.signal)
  if (seq !== previewSeq) return
  clearGrace()
  previewAbort = null
  switch (result.kind) {
    case 'card':
      state.composer.preview = { state: 'ready', url, uploadId: result.uploadId, card: result.preview }
      return
    case 'limited':
      // Asked again once the server says it will listen; nothing is shown.
      state.composer.preview = { ...emptyPreview(), url }
      schedulePreview(url, result.retryAfterSec * 1000)
      return
    case 'unavailable':
      previewsUnavailable = true
      state.composer.preview = { ...emptyPreview(), state: 'none', url }
      return
    default:
      state.composer.preview = { ...emptyPreview(), state: 'none', url }
  }
}

/** The sender's no, before sending. The handle is abandoned, not returned:
 *  it is single-use and expires unconsumed, and the draft is not asked again. */
export function dismissPreview() {
  const p = state.composer.preview
  if (p.state === 'dismissed') return
  abandonPreview()
  state.composer.preview = { ...emptyPreview(), state: 'dismissed', url: p.url }
}

/**
 * ATTACH, after the file dialog. The pre-check runs BEFORE anything is
 * composed: a refused file writes no outbox entry and is told inline. An
 * accepted one replaces whatever image was held (one per message), and a
 * refused one leaves what was held where it was.
 */
async function pickImage(file: Blob & { name?: string }): Promise<boolean> {
  const verdict = await precheckImage(file)
  if (!verdict.ok) {
    refuseAttach(verdict.message, file.name ?? null, verdict.reason === 'size' ? megabytes(file.size) : extensionTag(file.name))
    return false
  }
  state.composer.attachment = { blob: file, ...(file.name ? { filename: file.name } : {}) }
  state.composer.attachError = null
  return true
}

/** One refusal, replacing any previous one: the message every entrance shares
 *  and the file facts only the open zone shows. */
function refuseAttach(message: string, name: string | null, tag: string | null) {
  state.composer.attachError = message
  state.composer.attachRefusal = { message, name, tag }
}

const megabytes = (bytes: number) => `${(bytes / (1024 * 1024)).toFixed(1)} MB`
/** The extension as the person named it, only when it is a plain short one. */
const extensionTag = (name: string | undefined) => {
  const ext = name?.includes('.') ? name.slice(name.lastIndexOf('.') + 1) : ''
  return /^[A-Za-z0-9]{1,5}$/.test(ext) ? ext.toUpperCase() : null
}

/** Open the drop zone (CANT-354). It opens only where an attach could succeed
 *  now: the outbox's own predicate, and never under a recording. */
export function openAttachZone() {
  if (state.composer.recording || !canAttachFile.value) return
  state.composer.attachOpen = true
}

/** Close it; the refusal line goes with it. */
export function closeAttachZone() {
  if (!state.composer.attachOpen) return // a hint outside a closed zone is not this function's to clear
  state.composer.attachOpen = false
  state.composer.attachError = null
  state.composer.attachRefusal = null
}

export function toggleAttachZone() {
  if (state.composer.attachOpen) closeAttachZone()
  else openAttachZone()
}

/** Where an image came from. It changes no outcome: it exists so a test can
 *  prove the three entrances agree, and so a later row can decide whether to
 *  close the drop zone. */
export type AttachSource = 'chooser' | 'drop' | 'paste'

/**
 * THE ONE GATE for an image entering the composer, whichever way it arrived
 * (CANT-352 under CANT-349). Nothing in a component calls `pickImage`; the
 * chooser, a drop and a paste all come here, so a refusal reads the same from
 * all three and none of them writes an outbox entry.
 *
 *   1. several files: the whole drop is refused, nothing is held
 *   2. ATTACH is not enabled (offline, resyncing, terminal, not ready): the
 *      outbox's own predicate, one word for all of them, never a component's
 *      own check of `connection.state`
 *   3. the pre-check, then hold (`pickImage`)
 */
export async function attachImage(files: FileList | readonly File[], _source: AttachSource): Promise<void> {
  if (files.length === 0) return
  if (files.length > 1) {
    refuseAttach(ONE_IMAGE_MESSAGE, null, `${files.length} FILES`)
    return
  }
  const file = files[0]!
  if (!canAttachFile.value) {
    refuseAttach(ComposeRefused.pickedFileOffline, file.name, null)
    return
  }
  // A held image closes the zone; a refusal leaves it open with its one line.
  if (await pickImage(file)) closeAttachZone()
}

/** The part of a DragEvent the thread's drop rule reads, so a test can hand it
 *  a plain object. */
export interface DragLike {
  dataTransfer: { types: ArrayLike<string>; files: FileList | readonly File[] } | null
  preventDefault(): void
}

/**
 * Whether the thread's DROP TO ATTACH overlay is on screen (CANT-355 under
 * CANT-349, canvas 08 ATT-05). `threadDragDepth` counts enters minus leaves,
 * because a drag crossing from the pane into one of its children fires
 * `dragenter` on the child before `dragleave` on the parent; a boolean would
 * flicker off and on at every child boundary.
 */
export const threadDropActive = ref(false)
let threadDragDepth = 0

function endThreadDrag() {
  threadDragDepth = 0
  threadDropActive.value = false
}

/** Only a drag carrying files is claimed; dragged text and links go where they
 *  were going. While recording the drag is swallowed without a word: the file
 *  default is still cancelled (so the browser does not navigate to it), but no
 *  overlay is drawn and nothing is attached. */
function claimsDrag(event: DragLike): boolean {
  if (!dragCarriesFiles(event.dataTransfer?.types)) return false
  event.preventDefault()
  return true
}

export function threadDragEnter(event: DragLike): void {
  if (!claimsDrag(event)) return
  threadDragDepth++
  threadDropActive.value = !state.composer.recording
}

export function threadDragOver(event: DragLike): void {
  claimsDrag(event)
}

export function threadDragLeave(event: DragLike): void {
  if (!dragCarriesFiles(event.dataTransfer?.types)) return
  threadDragDepth = Math.max(0, threadDragDepth - 1)
  if (threadDragDepth === 0) threadDropActive.value = false
}

/** A drop anywhere on the thread goes through the one gate, like the chooser
 *  and the paste. The in-composer zone handles its own drop and stops it
 *  reaching here, so a file is never attached twice. */
export function threadDrop(event: DragLike): void {
  const carried = claimsDrag(event)
  endThreadDrag()
  if (!carried || state.composer.recording) return
  void attachImage([...(event.dataTransfer?.files ?? [])], 'drop')
}

/** The part of a ClipboardEvent the paste rule reads, so a test can hand it a
 *  plain object. */
export interface PasteLike {
  clipboardData: { files: FileList | readonly File[]; getData(format: string): string } | null
  preventDefault(): void
}

/**
 * A paste on the composer's textarea (CANT-353 under CANT-349). The rule:
 *
 *   - image files on the clipboard (type `image/*`) go to the one gate, as
 *     `'paste'`; HEIC, SVG and several-at-once are refused there, not here
 *   - the default paste is cancelled only when there is NO text with them. A
 *     clipboard that carries text as well (some apps put both) still pastes
 *     its text, and the image is held in addition
 *   - no image file (plain or rich text, a non-image file): nothing happens,
 *     the paste reaches the textarea exactly as before
 *   - while recording the field is not on screen; the guard here keeps a stray
 *     event from holding an image under a recording
 */
export function pasteIntoComposer(event: PasteLike): void {
  if (state.composer.recording) return
  const data = event.clipboardData
  if (!data) return
  const images = [...data.files].filter((f) => f.type.startsWith('image/'))
  if (images.length === 0) return
  if (data.getData('text/plain') === '') event.preventDefault()
  void attachImage(images, 'paste')
}

export function removeAttachment() {
  state.composer.attachment = null
  state.composer.attachError = null
}

/**
 * Whether ATTACH is enabled: the outbox's own predicate and nothing the
 * composer adds (CANT-247 ruling 4 → A). `state.connection` and the outbox view
 * are read only so this recomputes when either moves; the answer is the
 * outbox's.
 */
export const canAttachFile = computed(() => {
  void state.connection
  void outboxView.value
  return current?.canAttachFile() ?? false
})

/* NOTHING LOCALLY MOVES A SEND TO `sent` EXCEPT AN ACK, and nothing ever moves
 * your own message to `delivered`. CANT-90 settled that your own message is
 * `sent` until another member's receipt passes it and `read` after: D1
 * declined delivery receipts, so no response can carry that rung, and a
 * client inventing it is exactly the claim Invariant 3 forbids. The timer
 * that used to walk a send up the ladder is gone with the ladder. */

/** RETRY on a failed entry: back to pending, same clientId. */
export async function retry(clientId: string) {
  if (cannotSend()) return
  await (await outboxReady).retry(clientId)
}

/** DELETE on a failed entry — the local copy only. */
export async function discard(clientId: string) {
  await (await outboxReady).discard(clientId)
}

function previewOf(m: Message): {
  kind: 'text' | 'voice' | 'image' | 'link'
  preview: string
  durationMs?: number
  url?: string
} {
  const voice = voiceOf(m)
  if (voice) {
    return {
      kind: 'voice',
      preview: transcriptText(voice) ?? '',
      durationMs: voice.durationMs,
    }
  }
  const image = m.attachments?.find((a) => a.kind === 'image')
  if (image && image.kind === 'image') {
    return { kind: 'image', preview: image.filename }
  }
  // A card is the server's `link` ReplyRef, whose preview is the source's own
  // text and may be empty; the stub draws its own label for that.
  if (m.attachments?.some((a) => a.kind === 'link')) return { kind: 'link', preview: m.text ?? '' }
  const url = m.text?.match(/\b[\w.-]+\.[a-z]{2,}\/\S*/i)?.[0]
  if (url) return { kind: 'link', preview: url, url: `https://${url}` }
  return { kind: 'text', preview: m.text ?? '' }
}

/* ── connection ────────────────────────────────────────────────────────── */

/**
 * The rooms still behind their `head_seq`: a conversation holds fewer
 * messages than its head says exist. DERIVED, NEVER STORED (CANT-37's loose
 * end) — from the same two facts `connectionInfo`'s `synced / total` is, per
 * room rather than summed, so the two cannot disagree about whether there is
 * anything left to fetch.
 */
export function roomsPendingIn(conversations: readonly Conversation[], messages: readonly Message[]): number {
  const held = new Map<string, number>()
  for (const m of messages) held.set(m.conversationId, (held.get(m.conversationId) ?? 0) + 1)
  return conversations.filter((c) => (held.get(c.id) ?? 0) < c.headSeq).length
}

/** When the session was last found not ready, for the banner's quiet bound
 *  (CANT-391); null while one is. */
let downSince: number | null = null

/** The banner's facts, from the transport's status. `roomsPending` rides
 *  only beside a real `total`: "0 ROOMS PENDING" before a page has landed
 *  would be the same false claim a 0 / 0 is. */
function showStatus(s: TransportStatus) {
  readMarks.linkChanged()
  const now = Date.now()
  downSince = s.ready ? null : (downSince ?? now)
  const info = connectionInfo(s, {
    now,
    downForMs: downSince === null ? 0 : now - downSince,
    online: typeof navigator !== 'undefined' ? navigator.onLine : undefined,
  })
  if (info.state === 'resyncing' && info.total !== undefined) {
    info.roomsPending = roomsPendingIn(state.conversations, state.messages)
  }
  state.connection = info
  // A typing list is a fact about a live session; one that has ended says
  // nothing about who is typing now.
  if (!s.ready) state.typing = {}
}

/** RETRY NOW / RECONNECT: dial at once rather than at the end of the wait. */
export function retryNow() {
  live?.transport.retryNow()
}

/* ── recording ─────────────────────────────────────────────────────────── */

let recordTicker: ReturnType<typeof setInterval> | null = null
let capture: Capture | null = null
/** The permission prompt is open: a second click must not open a second take. */
let starting = false

/** The recorder RECORD uses: the browser's, behind `VOICE_SEND_ENABLED`, which
 *  is off until CANT-56 makes a voice message sendable (CANT-247 ruling 0 → B).
 *  Replaceable so a test can switch it on with a scripted capture. */
const recorderRef = shallowRef<Recorder>(shippedRecorder())
export function configureRecorder(next: Recorder = shippedRecorder()) {
  recorderRef.value = next
}

/** Whether RECORD is offered: the gate, nothing else. REC is drawn disabled
 *  while it is off. */
export const canRecord = computed(() => recorderRef.value.enabled)

/**
 * Start a take. Nothing is shown as recording until the microphone is actually
 * granted: a denial (or no microphone, or no `MediaRecorder`) leaves the
 * composer idle and says so inline, never as a dead red dot. While the gate is
 * off this does nothing at all.
 */
export async function startRecording() {
  const recorder = recorderRef.value
  if (!recorder.enabled || state.composer.recording || starting || cannotSend()) return
  closeAttachZone() // it does not come back when the take ends (CANT-354)
  state.composer.attachError = null
  starting = true
  try {
    capture = await recorder.start()
  } catch (e) {
    state.composer.attachError = e instanceof RecorderRefused ? e.message : RECORDER_MESSAGES.failed
    return
  } finally {
    starting = false
  }
  state.composer.recording = true
  state.composer.recordingSec = 0
  recordTicker = setInterval(() => state.composer.recordingSec++, 1000)
}

/**
 * End the take. SEND composes ONE voice attachment with the bytes exactly as
 * recorded and `durationMs` from the recorder's own clock (display only; the
 * server measures its own). There is no `peaks` field on the draft and none is
 * ever computed here (Invariant 3).
 */
export async function stopRecording(sendIt: boolean) {
  if (recordTicker) clearInterval(recordTicker)
  recordTicker = null
  const taken = capture
  capture = null
  state.composer.recording = false
  if (!taken) return
  if (!sendIt || cannotSend()) {
    taken.cancel()
    return
  }
  let recorded: { blob: Blob; durationMs: number }
  try {
    recorded = await taken.stop()
  } catch (e) {
    state.composer.attachError = e instanceof RecorderRefused ? e.message : RECORDER_MESSAGES.failed
    return
  }
  const outbox = await outboxReady
  await outbox.compose({
    conversationId: state.activeId,
    attachments: [{ kind: 'voice', blob: recorded.blob, durationMs: recorded.durationMs, upload: 'pending' }],
  })
}

/* ── playback ──────────────────────────────────────────────────────────── */

let playTicker: ReturnType<typeof setInterval> | null = null

export function togglePlay(messageId: string) {
  const p = state.playback
  if (p.messageId === messageId && p.playing) {
    p.playing = false
    if (playTicker) clearInterval(playTicker)
    playTicker = null
    return
  }
  if (p.messageId !== messageId) {
    p.messageId = messageId
    p.progress = 0
  }
  p.playing = true
  if (playTicker) clearInterval(playTicker)
  playTicker = setInterval(() => {
    const voice = voiceOf(messageById(p.messageId ?? ''))
    if (!voice) return
    // 100ms of wall-clock time per tick, scaled by rate, over the clip's own
    // duration — both sides in milliseconds now, so the fraction is the same
    // ratio the seconds-based version computed.
    p.progress += (100 * p.rate) / voice.durationMs
    if (p.progress >= 1) {
      p.progress = 1
      p.playing = false
      if (playTicker) clearInterval(playTicker)
      playTicker = null
    }
  }, 100)
}

export function seek(messageId: string, fraction: number) {
  state.playback.messageId = messageId
  state.playback.progress = Math.min(1, Math.max(0, fraction))
}

export function cycleRate() {
  const rates = [1, 1.5, 2]
  const i = rates.indexOf(state.playback.rate)
  state.playback.rate = rates[(i + 1) % rates.length]
}

export function progressFor(messageId: string): number {
  return state.playback.messageId === messageId ? state.playback.progress : 0
}

/* ── search ────────────────────────────────────────────────────────────── */

export interface SearchHit {
  message: Message
  conversation: Conversation
  type: 'TXT' | 'VOX'
  snippet: string
  /** Voice hits seek the audio to the matched word, not just the message. */
  jumpToMs?: number
  /** A pending transcript still appears — labelled as not-yet-searchable. */
  notSearchableYet?: boolean
}

export const searchHits = computed<SearchHit[]>(() => {
  const q = state.query.trim().toLowerCase()
  if (!q) return []
  const hits: SearchHit[] = []

  for (const m of state.messages) {
    const conversation = state.conversations.find((c) => c.id === m.conversationId)
    if (!conversation) continue
    const voice = voiceOf(m)

    if (m.text && m.text.toLowerCase().includes(q)) {
      hits.push({ message: m, conversation, type: 'TXT', snippet: m.text })
      continue
    }

    if (voice) {
      const text = transcriptText(voice)
      if (text && text.toLowerCase().includes(q)) {
        const segment = voice.transcript.segments?.find((s) =>
          s.text.toLowerCase().includes(q),
        )
        hits.push({
          message: m,
          conversation,
          type: 'VOX',
          snippet: ellipsize(text, q),
          jumpToMs: segment?.atMs,
        })
        continue
      }
      // Silently omitting these would make search feel like it lost things.
      // conversationTitle, not conversation.name: a direct is matched on who
      // it is actually with, not on a string that can go stale the moment
      // the wire carries an identity to prefer instead (CANT-141).
      if (
        voice.transcript.state === 'pending' &&
        (conversationTitle(conversation).toLowerCase().includes(q) ||
          user(m.authorId).name.toLowerCase().includes(q))
      ) {
        hits.push({
          message: m,
          conversation,
          type: 'VOX',
          snippet: `matched on filename and sender only · ${voice.durationMs}`,
          notSearchableYet: true,
        })
      }
    }
  }

  return hits.sort((a, b) => b.message.at.localeCompare(a.message.at))
})

export const hitCounts = computed(() => {
  const all = searchHits.value
  return {
    all: all.length,
    text: all.filter((h) => h.type === 'TXT').length,
    voice: all.filter((h) => h.type === 'VOX').length,
    images: 0,
  }
})

/** Trims a long transcript to the neighbourhood of the match. */
function ellipsize(text: string, q: string, radius = 64): string {
  const i = text.toLowerCase().indexOf(q)
  if (i < 0) return text
  const start = Math.max(0, i - radius)
  const end = Math.min(text.length, i + q.length + radius)
  return (start > 0 ? '…' : '') + text.slice(start, end).trim() + (end < text.length ? '…' : '')
}

export function openSearch() {
  state.view = 'search'
}

export function closeSearch() {
  state.view = 'thread'
}

/** CANT-270 — the new-conversation picker takes the main pane. */
export function openNew() {
  state.view = 'new'
}

export function closeNew() {
  state.pendingOpenId = ''
  if (state.view === 'new') state.view = 'thread'
}

/**
 * Open a conversation the server has just returned from a create (CANT-270).
 * Nothing is written to the journal from here: a conversation enters `state`
 * only through the transport's projection, so that one holding is the only
 * holding. A conversation the journal already holds (a second pick of the same
 * person) opens at once. One it does not hold yet is the server's to deliver —
 * creating it moved a metadata marker, so a catch-up carries it — and it opens
 * when `showProjection` sees it land. Resolves true when it opened at once.
 */
export function openConversation(c: Conversation): boolean {
  if (state.conversations.some((x) => x.id === c.id)) {
    state.pendingOpenId = ''
    select(c.id)
    return true
  }
  state.pendingOpenId = c.id
  live?.transport.catchUp()
  return false
}

/** CANT-38 — login, device naming and the session list. */
export function openAccount() {
  state.view = 'account'
}

export function closeAccount() {
  state.view = 'thread'
}

let washTimer: ReturnType<typeof setTimeout> | undefined

export function setThreadPane(next: ThreadPane | null) {
  pane = next
}

export function leaveThread(conversationId: string, place: Place | null) {
  leftPlace = { conversationId, place }
}

/** The thread mounts afresh: a head drawn for a point that is gone goes. */
export function threadMounted() {
  if (!state.returnPoint) state.headRow = null
}

/** The pane has scrolled to a jump (or found it did not need to). `moved` is
 *  whether the reading place changed; a jump that did not lost no place. */
export function landed(moved: boolean) {
  const proposal = state.proposal
  state.proposal = null
  state.returnPoint = keepPoint(state.returnPoint, proposal, moved)
  if (moved) state.headRow = state.returnPoint?.target ?? null
}

/** The control is pressed: put the reader back, and it is done. Not a jump:
 *  no wash, and no new return point. */
export function pressReturn() {
  const point = state.returnPoint
  if (!point) return
  pane?.restore(point.place)
  state.returnPoint = lifetime(point, 'pressed')
}

/** The reader's own scroll reached the bottom. */
export function readerReachedBottom() {
  if (state.returnPoint) state.returnPoint = lifetime(state.returnPoint, 'reader-bottom')
}

/** Jump to a message from search or a reply stub, and play the arrival wash.
 *  `from` is the message holding the stub that was tapped: the label's time
 *  (CANT-479, ruling 3). A search hit has none, and names the last message that
 *  was on screen. */
export function jumpTo(messageId: string, seekMs?: number, from?: { at: string }) {
  const m = messageById(messageId)
  if (!m) return
  restoreId = ''
  // Read before anything moves. A hit in another conversation has no reading
  // place in this one, so it offers no way back (ruling 2).
  const same = m.conversationId === state.activeId
  const place = !same
    ? null
    : pane
      ? pane.place()
      : leftPlace?.conversationId === state.activeId
        ? leftPlace.place
        : null
  const at = from?.at ?? (place ? messageById(place.messageId)?.at : undefined)
  setActive(m.conversationId)
  state.proposal = place && at ? { conversationId: m.conversationId, target: messageId, place, at } : null
  state.view = 'thread'
  state.arrivedAt = messageId
  state.landing = messageId

  const voice = voiceOf(m)
  if (voice && seekMs !== undefined) {
    seek(messageId, seekMs / voice.durationMs)
  }

  // The rule stays until the next scroll; the wash fades on its own.
  clearTimeout(washTimer)
  washTimer = setTimeout(() => {
    state.arrivedAt = null
  }, 4000)
}

/* ── the transport word (CANT-221) ──────────────────────────────────────── */

/**
 * The last word of the thread header: `TLS` for an `https:` origin and
 * `CLEARTEXT` for anything else — the Flutter client's two words and its rule
 * (`addressIsSecure`, app/lib/store/address.dart), so both clients say the
 * same thing about one server.
 *
 * THE SAME TEST THE TRANSPORT DIALS BY. `createTransport` picks `wss:` over
 * `ws:` on `new URL(baseUrl).protocol === 'https:'`, so the word is read the
 * same way and cannot contradict the socket it describes.
 *
 * AN UNKNOWN ORIGIN IS NOT A SECURE ONE. '' — no session yet — and anything
 * that does not parse read CLEARTEXT, because TLS is a claim and this is the
 * surface that must not make one it cannot keep (invariant 3). Never `E2E`:
 * there is no input for which this returns it.
 */
export function transportWord(origin: string): 'TLS' | 'CLEARTEXT' {
  try {
    return new URL(origin).protocol === 'https:' ? 'TLS' : 'CLEARTEXT'
  } catch {
    return 'CLEARTEXT'
  }
}

/** `transportWord` over the origin the session actually talks to. */
export const transportLabel = computed(() => transportWord(state.origin))

/* ── the outbox's wiring ────────────────────────────────────────────────── */

let current: Outbox | null = null
/** The adapter the current outbox is wired to, when this module built it;
 *  detached on a reconfigure. */
let adapter: TransportOutbox | null = null
let shipped: Transport | null = null

/**
 * The transport the outbox is wired to BEFORE A DEVICE IS ENROLLED: built and
 * never started. Until `startSession` hands `useTransport` a live one, no
 * socket opens, `ready` never goes true, and every entry renders honestly
 * QUEUED. The credential refuses rather than inventing an identity, so a
 * stray `start()` fails its dial and claims nothing.
 */
function shippedTransport(): Transport {
  shipped ??= createTransport({
    baseUrl: typeof location !== 'undefined' ? location.origin : 'http://localhost',
    credential: heldCredential(() => {
      throw new Error('no enrolled device: startSession() has not run')
    }),
    clientVersion: webClientVersion(),
  })
  return shipped
}

/**
 * Build the outbox this app renders. Every seam is replaceable: the outbox's
 * own tests pass a MemoryOutboxStore and a ScriptedTransport, and
 * `useTransport` an adapter over a live CANT-35 transport.
 *
 * The defaults are the shipped app's: IndexedDB `catenary-outbox` where it
 * exists, the Web Lock and BroadcastChannel where they exist, the adapter
 * over the unstarted transport above until `startSession` replaces it, and
 * NO UPLOADER — the outbox's own default refuses every attachment with
 * "Attachments can't be sent yet". That default is for a bare outbox and the
 * outbox's own tests: `startSession` passes the real uploader (CANT-313)
 * through `useTransport`, and the round trip is what fails if it does not.
 */
export async function configureOutbox(
  seams: Partial<Omit<OutboxOptions, 'onChange' | 'accountId'>> = {},
): Promise<Outbox> {
  current?.close()
  current = null
  // Detach the previous adapter and build this one BEFORE the first await, so
  // a reconfigure that overtakes this one while the store opens still finds
  // it — and closes it — rather than leaving it attached.
  adapter?.close()
  adapter = null
  const transport = seams.transport ?? (adapter = new TransportOutbox(shippedTransport()))
  const browser = typeof window !== 'undefined'
  // Where IndexedDB is absent or refuses to open (SSR, or a private window),
  // the outbox still works for this page's life — and with no storage API
  // handed to it, the standing line says unsent messages may not be kept.
  let durable = typeof indexedDB !== 'undefined'
  let store: OutboxStore
  if (seams.store) store = seams.store
  else if (!durable) store = new MemoryOutboxStore()
  else {
    try {
      store = await IdbOutboxStore.open()
    } catch {
      durable = false
      store = new MemoryOutboxStore()
    }
  }
  const nav = typeof navigator !== 'undefined' ? navigator : undefined
  const outbox = await Outbox.open({
    store,
    transport,
    accountId: state.me,
    lock: seams.lock ?? (nav?.locks ? new WebLockDrainLock(nav.locks) : new InProcessLockHub().lock()),
    channel: seams.channel !== undefined ? seams.channel : browser && typeof BroadcastChannel !== 'undefined' ? new BroadcastOutboxChannel() : null,
    storage: seams.storage !== undefined ? seams.storage : durable ? (nav?.storage ?? null) : null,
    ...(seams.clock ? { clock: seams.clock } : {}),
    ...(seams.random ? { random: seams.random } : {}),
    ...(seams.uploader ? { uploader: seams.uploader } : {}),
    ...(seams.faults ? { faults: seams.faults } : {}),
    onChange: (view) => {
      outboxView.value = view
    },
  })
  current = outbox
  outboxView.value = outbox.view()
  return outbox
}

/** Resolves once the outbox has loaded. Every action that touches it waits
 *  on this; a reconfigure replaces it. */
export let outboxReady: Promise<Outbox> = configureOutbox()

/** Rebuild the outbox over new seams, and make every action use it. */
export function useOutbox(seams: Parameters<typeof configureOutbox>[0]): Promise<Outbox> {
  outboxReady = configureOutbox(seams)
  return outboxReady
}

/** Rebuild the outbox over a CANT-35 transport — `startSession`'s one call
 *  once it has built and started the live one. The transport stays the
 *  caller's to stop; a reconfigure detaches the adapter from it. */
export function useTransport(
  transport: Transport,
  logger: Logger = consoleLogger,
  options: { uploader?: Uploader } = {},
): Promise<Outbox> {
  const a = new TransportOutbox(transport, logger)
  const ready = useOutbox({ transport: a, ...(options.uploader ? { uploader: options.uploader } : {}) })
  // `configureOutbox` has run to its first await, so this is recorded after
  // it detached the previous adapter, and the next reconfigure detaches it.
  adapter = a
  return ready
}

/* ── the live session (CANT-39) ─────────────────────────────────────────── */

export interface SessionSeams {
  /** The server's origin, `http://` or `https://` — `location.origin` in the
   *  app, where the Go binary (or Vite's dev proxy) serves both. */
  baseUrl: string
  /** Where the enrolled credential is held: `IdbCredentialStore` in a
   *  browser (account.ts's `credentialStore()`), a memory store in the smoke. */
  store: CredentialStore
  /** Default: a fresh in-memory journal, the transport's own. */
  journal?: Journal
  lock?: Lock
  fetch?: typeof globalThis.fetch
  WebSocket?: WebSocketCtor
  logger?: Logger
  /** The page the edge's sign-in wall is recovered in. Default: the browser's. */
  edgePage?: EdgePage
  /** The preview call. Default: the real one over the SAME credential. */
  linkPreviews?: LinkPreviewClient
  /** The outbox's `Uploader`. Default: the real one (`createUploader`) over
   *  the SAME credential instance the transport holds. Replaceable only so a
   *  test can script it. `startSession` always passes one; `useTransport`'s
   *  own option is optional, so a root that forgot it compiles (CANT-247), and
   *  the round trip's negative control is what catches that. */
  uploader?: Uploader
}

interface LiveSession {
  transport: Transport
  logger: Logger
  end(): void
}

let live: LiveSession | null = null
/** Bumped by every start and end, so a start overtaken while it awaited the
 *  credential store abandons itself rather than running beside its successor. */
let sessionRun = 0

/** The live transport, or null before a device is enrolled. */
export const liveTransport = (): Transport | null => live?.transport ?? null

/**
 * Wire this app to a live server (CANT-35 ruling 8 → A): the enrolled
 * credential, `start()`, the journal projected into `state`, and the outbox
 * rebuilt over the same transport. Resolves true once the transport is
 * started, false when this device holds no credential — the one case that
 * starts no transport at all (CANT-152), and the caller's cue to show the
 * login form.
 *
 * ENDS ANY SESSION ALREADY RUNNING FIRST, so the same call is also the
 * restart a login or a re-enrollment needs: a credential terminal ends only
 * on a relaunch or a re-enrollment (CANT-31 §6), and a terminal transport
 * refuses `start()` — a new credential gets a new transport.
 *
 * THE PROJECTION IS CANT-35's, NOT A SECOND ONE: `project` over whatever the
 * journal already holds (a durable journal holds the last visit), then
 * `projectApplied` folded over every `Applied` after it — the equivalence
 * CANT-151 tests is what makes the two a single view.
 */
export async function startSession(seams: SessionSeams): Promise<boolean> {
  endSession()
  const run = sessionRun
  const held = await seams.store.read()
  if (run !== sessionRun || !held) return false

  // THE JOURNAL IS CLAIMED BEFORE ANYTHING IS BUILT OVER IT (CANT-230). A
  // re-enrollment writes the pair and then wipes the journal, as two writes;
  // a tab closed between them leaves this account's credential over another
  // account's records and cursor. The claim wipes a journal that is someone
  // else's, here, whatever was or was not written before. It is a second
  // await, so the overtake check is made again after it: a start overtaken
  // while its claim was being written builds no transport.
  if (seams.journal) {
    await seams.journal.claim(held.userId)
    if (run !== sessionRun) return false
  }

  // Another account's records are not this one's, whatever a reused journal
  // says; a fresh start for the same account keeps what is on screen until
  // the journal's own projection replaces it.
  if (state.me !== held.userId) {
    const firstStart = state.me === ''
    state.me = held.userId
    state.users = {}
    state.conversations = []
    state.messages = []
    // The first start of a page load goes through here too (`me` is empty),
    // and it is exactly when the URL's conversation is waiting to be restored.
    if (!firstStart) restoreId = ''
    setActive('')
    state.pendingOpenId = ''
    readMarks.reset()
  }
  state.typing = {}
  downSince = null
  const logger = seams.logger ?? consoleLogger
  // ONE CREDENTIAL INSTANCE FOR THE SESSION: the transport's and the uploader's
  // are the same object, so a refresh by one is never a second presentation of
  // a spent token by the other (CANT-29 reuse detection).
  const credential = createRefreshingCredential({
    baseUrl: seams.baseUrl,
    store: seams.store,
    logger,
    ...(seams.lock ? { lock: seams.lock } : {}),
    ...(seams.fetch ? { fetch: seams.fetch } : {}),
  })
  const transport = createTransport({
    baseUrl: seams.baseUrl,
    credential,
    logger,
    ...(seams.edgePage ? { edgePage: seams.edgePage } : {}),
    clientVersion: webClientVersion(),
    ...(seams.journal ? { journal: seams.journal } : {}),
    ...(seams.fetch ? { fetch: seams.fetch } : {}),
    ...(seams.WebSocket ? { WebSocket: seams.WebSocket } : {}),
  })
  // EVERY OTHER CALL OF THIS SESSION MEETS THE SAME EDGE (CANT-400). The
  // transport and the credential wrap their own.
  const fetchFn = edgeAwareFetch(
    seams.fetch ?? ((input, init) => globalThis.fetch(input, init)),
    () => transport.edgeAuthRequired(),
  )
  // The one place the header's transport word gets its input, and only once
  // a transport exists over it: `createTransport` throws on an origin it
  // cannot dial, and an origin nothing was built over is not one to name.
  state.origin = seams.baseUrl

  let projection: Projection = EMPTY_PROJECTION
  const show = (next: Projection) => {
    projection = next
    showProjection(projection)
    readMarks.heldChanged()
    showStatus(transport.status())
  }
  show(projectJournal(transport.snapshot()))

  // The countdown the banner reads ticks between status changes, so the
  // status is re-read once a second while nothing else moves it.
  const ticker = setInterval(() => showStatus(transport.status()), 1000)
  // CANT-262: the self conversation is ensured once, after this session's first
  // completed catch-up, and only when the journal holds none (CANT-254 ruling
  // 3 → B). Nothing a person reads is written on failure.
  const ensureSelf = createEnsureSelf({
    holdsSelf: () => state.conversations.some(isSelf),
    request: () =>
      requestSelfConversation({
        baseUrl: seams.baseUrl,
        store: seams.store,
        ...(seams.lock ? { lock: seams.lock } : {}),
        fetch: fetchFn,
      }),
    afterCreated: () => transport.catchUp(),
  })
  const offs = [
    transport.onApply((applied) => {
      if (applied.wiped) readMarks.wipe()
      show(projectApplied(projection, applied))
    }),
    transport.subscribe(showStatus),
    transport.subscribe((s) => ensureSelf.observe(s)),
    transport.onTyping((f) => {
      state.typing[f.conversationId] = [...f.userIds]
    }),
  ]
  live = {
    transport,
    logger,
    end() {
      clearInterval(ticker)
      for (const off of offs) off()
      transport.stop()
    },
  }
  configureLinkPreviews(
    seams.linkPreviews ??
      createLinkPreviewClient({ baseUrl: seams.baseUrl, credential, fetch: fetchFn }),
  )
  transport.start()
  showStatus(transport.status())
  await useTransport(transport, logger, {
    uploader:
      seams.uploader ??
      createUploader({ baseUrl: seams.baseUrl, credential, fetch: fetchFn }),
  })
  return true
}

/** Stop the live transport and stop listening to it. What it projected stays
 *  on screen: ending a session is not forgetting what the server said. */
export function endSession() {
  sessionRun++
  live?.end()
  live = null
  readMarks.linkChanged()
}

/**
 * Put a projection on screen, and — the first time there is anything to open
 * — open on the top of the rail, exactly as the old boot did with its fixed
 * Kitchen Table. Opening marks nothing: that takes the screen (CANT-454).
 */
function showProjection(p: Projection) {
  state.messages = p.messages
  state.conversations = p.conversations
  state.users = p.users
  if (state.pendingOpenId && state.conversations.some((c) => c.id === state.pendingOpenId)) {
    const id = state.pendingOpenId
    state.pendingOpenId = ''
    select(id)
    return
  }
  // THE URL'S CONVERSATION BEFORE THE RAIL'S FIRST: the first thing on screen
  // is the one the reader had open, so there is no flash of another thread. It
  // is kept pending while it is not in the list (a journal's first projection
  // can precede the page that carries it) and given up on select().
  if (restoreId && state.conversations.some((c) => c.id === restoreId)) {
    const id = restoreId
    restoreId = ''
    setActive(id)
    return
  }
  if (!state.conversations.some((c) => c.id === state.activeId)) {
    const first = rooms.value[0] ?? directs.value[0]
    setActive(first?.id ?? '')
  }
}

export { isOutboxMessage, state }
