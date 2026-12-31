<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { isOutboxMessage, type RenderedMessage } from '@/client-types'
import { clock, dayLabel, sameDay } from '@/lib/format'
import { followsArrival, notReached } from '@/readmark'
import { keyScrolls, readerArrived, readingPlace, samePlace, scrollDelta, type Place } from '@/returnpoint'
import {
  activeConversation,
  activeLog,
  activeTail,
  conversationTitle,
  firstUnreadBelow,
  isSelf,
  landed,
  leaveThread,
  otherMember,
  persistNotice,
  pressReturn,
  readerReachedBottom,
  reportVisible,
  setThreadFront,
  setThreadPane,
  setThreadShown,
  threadMounted,
  state,
  threadDragEnter,
  threadDragLeave,
  threadDragOver,
  threadDrop,
  threadDropActive,
  threadRule,
  transportLabel,
  typingLabel,
} from '@/store'
import Composer from './Composer.vue'
import ConnectionBanner from './ConnectionBanner.vue'
import MessageRow from './MessageRow.vue'

interface DateRule { kind: 'date'; key: string; label: string }
interface UnreadRule { kind: 'unread'; key: string; label: string }
interface Row { kind: 'message'; key: string; message: RenderedMessage; previous?: RenderedMessage }

/** App renders this pane only while there is an active conversation. */
const conversation = computed(() => activeConversation.value!)

/** The header chip: the kind's word, then the transport. See the template. */
const chip = computed(() => {
  const c = conversation.value
  // JUST YOU states the one membership fact the server keeps for a `self`
  // conversation (exactly one member), and its last word is derived from the
  // origin like every other chip's, never a literal (CANT-254, Invariant 3).
  if (isSelf(c)) return `JUST YOU · ${transportLabel.value}`
  return c.kind === 'direct'
    ? `DIRECT · ${transportLabel.value}`
    : `${c.memberCount} MEMBERS · ${transportLabel.value}`
})

/** The header's title and what Composer's placeholder names (CANT-141): the
 *  other member's live name once it is known, `conversation.name` only as
 *  the fallback until it is. See conversationTitle's own doc for why one
 *  helper rather than reading `conversation.name` here directly. */
const title = computed(() => conversationTitle(conversation.value))

/** CANT-138: the other half of a direct conversation cannot read what is
 *  being typed at them — the header says so, quietly, when it is true. */
const otherDeactivated = computed(() => {
  const c = conversation.value
  return c?.kind === 'direct' && !!otherMember(c)?.deactivated
})

/**
 * The two rules that break the run of messages: a date change, and the point
 * the reader had got to. The unread rule is placed above a seq rather than at
 * a count from the end, so it lands correctly after a resync, and it is held
 * for the visit (CANT-454).
 *
 * After the log comes the outbox's tail (CANT-36): unacked entries, in the
 * order they were composed, never sorted in among the seqs — they have none.
 * An acked entry is already in the log at the server's seq. Neither kind can
 * place the unread rule; only a server record can.
 */
const rows = computed<(Row | DateRule | UnreadRule)[]>(() => {
  const out: (Row | DateRule | UnreadRule)[] = []
  const messages = [...activeLog.value, ...activeTail.value]
  const unread = threadRule.value
  let unreadDrawn = false

  messages.forEach((message, i) => {
    const previous = messages[i - 1]

    if (!previous || !sameDay(new Date(previous.at), new Date(message.at))) {
      out.push({ kind: 'date', key: `d-${message.id}`, label: dayLabel(message.at) })
    }

    if (unread && !unreadDrawn && !isOutboxMessage(message) && message.seq >= unread.before) {
      out.push({ kind: 'unread', key: `u-${message.id}`, label: `${unread.count} NEW` })
      unreadDrawn = true
    }

    out.push({ kind: 'message', key: message.id, message, previous })
  })

  return out
})

const typing = computed(() => typingLabel(state.activeId))

const scroller = ref<HTMLElement | null>(null)

/* ── following, or holding your place (CANT-454) ───────────────────────── */

/** At the bottom as of the last scroll. A viewport that changes size without
 *  one (the composer growing, the pane coming back) leaves it as it was. */
let atBottom = true
let drawnConversation = ''
let drawn = new Set<string>()

/* ── what arrived below (CANT-474, frames NEW-01 and NEW-02) ───────────── */

/** The furthest server seq this visit has had on screen or above it. */
let reached = 0
/** The messages from others past it: how many, and the first. */
const below = ref<{ count: number; first: number } | null>(null)

/** Taken only after a layout, in `measure`, so an arrival that is about to be
 *  followed never draws the pill for a frame. */
function countBelow() {
  const log = activeLog.value.map((m) => ({ seq: m.seq!, authorId: m.authorId }))
  const unreached = notReached(log, state.me, reached)
  below.value = unreached.length ? { count: unreached.length, first: unreached[0].seq } : null
}

/** At 900px and below the control floats above the composer (M14) and the
 *  head draws nothing for it, as the stylesheet's breakpoint does. */
const narrowQuery = typeof window !== 'undefined' ? window.matchMedia?.('(max-width: 900px)') : undefined
const narrow = ref(narrowQuery?.matches ?? false)
const onNarrow = (e: MediaQueryListEvent) => (narrow.value = e.matches)

/** CANT-483: the way back after a jump, held by the store apart from the wash. */
const returnPoint = computed(() => state.returnPoint)

/** M14 alone on a narrow pane; NEW-02 and M-NEW-02 beside the new-message pill,
 *  where only that pill is filled. Otherwise the jumped message's head has it. */
const returnFloats = computed(() => narrow.value || !!below.value)
const floatingReturn = computed(() => (returnFloats.value ? returnPoint.value : null))

/** To the first message not yet reached, at the top of the pane, with no
 *  motion. Focus moves to the thread, since the button may now be gone; the
 *  thread is a tab stop of its own, as Firefox makes any scroller. */
function goToFirstNew() {
  const el = scroller.value
  const row = el?.querySelector<HTMLElement>(`[data-seq="${below.value?.first}"]`)
  if (!el || !row) return
  threadScrolls()
  el.focus({ preventScroll: true })
  el.scrollTop += row.getBoundingClientRect().top - el.getBoundingClientRect().top
}

function toBottom() {
  const el = scroller.value
  if (!el) return
  threadScrolls()
  el.scrollTop = el.scrollHeight
}

const isAtBottom = (el: HTMLElement) => el.scrollHeight - el.scrollTop - el.clientHeight <= 4

/* ── where the reader is, and whose scroll it is (CANT-483) ────────────── */

/** The reading place the pane would have at `scrollTop`: the bottom-most server
 *  message intersecting it, and where its bottom edge sits from the pane's. */
function placeAt(el: HTMLElement, scrollTop: number): Place | null {
  const box = el.getBoundingClientRect()
  const shift = el.scrollTop - scrollTop
  const rows = [...el.querySelectorAll<HTMLElement>('[data-seq]')].map((row) => {
    const r = row.getBoundingClientRect()
    return { id: row.dataset.message!, top: r.top + shift, bottom: r.bottom + shift }
  })
  return readingPlace(rows, box.top, box.bottom)
}

function currentPlace(): Place | null {
  const el = scroller.value
  return el && el.clientHeight > 0 ? placeAt(el, el.scrollTop) : null
}

/** The press: that message back at that offset, with no motion, and keyboard
 *  focus on the thread since the button is about to be gone. The thread then
 *  takes "at the bottom" from where it landed. */
function restore(place: Place) {
  const el = scroller.value
  const row = el?.querySelector<HTMLElement>(`[data-message="${place.messageId}"]`)
  if (!el || !row) return
  threadScrolls()
  el.focus({ preventScroll: true })
  el.scrollTop += scrollDelta(row.getBoundingClientRect().bottom, el.getBoundingClientRect().bottom, place.offset)
  atBottom = isAtBottom(el)
  measureSoon()
}

/** A scroll is the reader's when a wheel, touch, scrolling key or a press on
 *  the scrollbar started it, the momentum after it included. Every other scroll
 *  (a landing, following an arrival, your own send, a `↓ N NEW` press, the
 *  observer holding the bottom) is the thread's, and takes ownership back. */
let reader = false
let touching = false
let dragging = false
let readerTimer: ReturnType<typeof setTimeout> | undefined
let lastTouchY = 0

function threadScrolls() {
  reader = false
  clearTimeout(readerTimer)
}

/** Without a touch or a drag in progress, ownership ends when the scroll does
 *  (`scrollend`), or after a pause if that never comes. */
function settleReader(ms: number) {
  clearTimeout(readerTimer)
  if (!touching && !dragging) readerTimer = setTimeout(() => (reader = false), ms)
}

/** A downward input fires no scroll once the pane is at the bottom, so it is
 *  taken as reaching it: the narrow pill can still be dismissed. */
function readerInput(towardBottom: boolean) {
  reader = true
  settleReader(700)
  const el = scroller.value
  if (towardBottom && el && isAtBottom(el)) readerReachedBottom()
}

function onWheel(e: WheelEvent) {
  readerInput(e.deltaY > 0)
}

/** A key scrolls the pane wherever focus is inside it, except where the key
 *  means something else: a field, a slider, or Space on a button or link. */
function onKeydown(e: KeyboardEvent) {
  if (e.ctrlKey || e.metaKey || e.altKey) return
  const way = keyScrolls(e.key, e.shiftKey)
  const target = e.target instanceof Element ? e.target : null
  if (!way || !target || target.closest('input, textarea, select, [contenteditable], [role="slider"]')) return
  if (e.key === ' ' && target.closest('button, a')) return
  readerInput(way === 'down')
}

function onTouchStart(e: TouchEvent) {
  touching = true
  reader = true
  clearTimeout(readerTimer)
  lastTouchY = e.touches[0]?.clientY ?? 0
}

function onTouchMove(e: TouchEvent) {
  const y = e.touches[0]?.clientY ?? lastTouchY
  // A finger moving up carries the content down.
  const towardBottom = y < lastTouchY
  lastTouchY = y
  const el = scroller.value
  if (towardBottom && el && isAtBottom(el)) readerReachedBottom()
}

/** The finger is up but the fling is not: ownership lasts until it stops. */
function onTouchEnd() {
  touching = false
  settleReader(3000)
}

/** A press on the scrollbar: the scroller itself is the target (rows cover the
 *  rest of its width), within the classic scrollbar's gutter to the right of
 *  `clientWidth` or, for an overlay one that takes none, its last 16px. */
function onPointerDown(e: PointerEvent) {
  const el = scroller.value
  if (!el || e.target !== el || e.button !== 0) return
  const box = el.getBoundingClientRect()
  if (e.clientX < Math.min(box.left + el.clientWidth, box.right - 16)) return
  dragging = true
  reader = true
  clearTimeout(readerTimer)
  window.addEventListener('pointerup', onPointerUp, { once: true })
  window.addEventListener('pointercancel', onPointerUp, { once: true })
}

function onPointerUp() {
  dragging = false
  settleReader(700)
}

function onScrollEnd() {
  if (!touching && !dragging) threadScrolls()
}

/* ── arriving at a message (CANT-481) ──────────────────────────────────── */

/** Scroll the pending jump's message to the middle of the pane, or to its top
 *  if it is taller than the pane. A thread that was not already on screen for
 *  it (search replaces the thread) is placed there with no scrolling, so
 *  nothing between is ever shown. False when there is no jump to take. */
function land(behavior: 'instant' | 'smooth'): boolean {
  const el = scroller.value
  const row = state.landing ? el?.querySelector<HTMLElement>(`[data-message="${state.landing}"]`) : null
  if (!el || !row) return false
  state.landing = null
  const goal = () => {
    const box = el.getBoundingClientRect()
    const at = row.getBoundingClientRect()
    return el.scrollTop + at.top - box.top - Math.max(0, (box.height - at.height) / 2)
  }
  // Whether the pane moves is decided from where it will land, clamped, not
  // from the pane right after `scrollTo` returns: a smooth landing has not
  // moved yet. A jump that moves nothing lost no place and shows no control.
  const target = Math.min(Math.max(goal(), 0), el.scrollHeight - el.clientHeight)
  const proposal = state.proposal
  const place = proposal ? placeAt(el, target) : null
  const headBefore = state.headRow
  landed(!proposal || !place || !samePlace(place, proposal.place))
  const go = () => {
    threadScrolls()
    el.scrollTo({ top: goal(), behavior })
    // Said here rather than left to the scroll event: the resize observer can
    // run first, and would take the pane back to the bottom.
    if (behavior === 'instant') atBottom = isAtBottom(el)
  }
  // A head drawn for the control moves the row: scroll once it is there.
  if (state.headRow !== headBefore) void nextTick().then(go)
  else go()
  return true
}

watch(
  () => [state.activeId, activeLog.value, activeTail.value] as const,
  async ([id]) => {
    // Keyed by `clientId` where there is one, so your own send is one arrival
    // and its ack is not a second.
    const messages = [...activeLog.value, ...activeTail.value]
    const arrived = messages.filter((m) => !drawn.has(m.clientId ?? m.id))
    const opened = id !== drawnConversation
    drawnConversation = id
    drawn = new Set(messages.map((m) => m.clientId ?? m.id))
    // A thread opens at the bottom, unless a jump is what opened it.
    if (opened) {
      // Everything held by then has been passed, except the unread messages
      // the badge counts when a jump opened it above them (CANT-479, ruling 4):
      // those are below the screen, and the pill counts them. Read ones never are.
      const unread = state.landing ? firstUnreadBelow(id) : undefined
      reached = unread !== undefined ? unread - 1 : (activeLog.value.at(-1)?.seq ?? 0)
      below.value = null
    }
    if (!opened && (arrived.length === 0 || !followsArrival(atBottom, arrived, state.me))) return
    atBottom = true
    // Asked before the wait: a mounting thread has taken the jump by the end of it.
    const jumping = opened && !!state.landing
    await nextTick()
    if (jumping) land('instant')
    else toBottom()
  },
  { immediate: true },
)

/* ── what is really on screen (CANT-454) ───────────────────────────────── */

let frame = 0

/** Report whether the pane is rendered, and which server messages have their
 *  bottom edge inside it. */
function measure() {
  frame = 0
  const el = scroller.value
  const shown = !!el && el.clientHeight > 0
  setThreadShown(shown)
  if (!el || !shown) return
  const box = el.getBoundingClientRect()
  const seqs: number[] = []
  for (const row of el.querySelectorAll<HTMLElement>('[data-seq]')) {
    const bottom = row.getBoundingClientRect().bottom
    // A pixel of grace for fractional layout.
    if (bottom > box.bottom + 1) break
    const seq = Number(row.dataset.seq)
    reached = Math.max(reached, seq)
    if (bottom > box.top) seqs.push(seq)
  }
  reportVisible(state.activeId, seqs)
  countBelow()
}

function measureSoon() {
  if (!frame) frame = requestAnimationFrame(measure)
}

let lastTop = 0

function onScroll() {
  const el = scroller.value
  if (el && el.clientHeight > 0) {
    atBottom = isAtBottom(el)
    // Only the reader's own scroll ends the way back (CANT-483), and only a
    // downward one: leaving the bottom is not reaching it.
    if (readerArrived(reader, atBottom, lastTop, el.scrollTop)) readerReachedBottom()
    lastTop = el.scrollTop
  }
  measureSoon()
}

const inFront = () => document.visibilityState === 'visible' && document.hasFocus()

function onFront() {
  measure()
  setThreadFront(inFront())
}

/** Some browsers still report focus during `blur`, so it is not asked. */
function onBlur() {
  setThreadFront(false)
}

let resized: ResizeObserver | null = null
let changed: MutationObserver | null = null

onMounted(() => {
  const el = scroller.value!
  resized = new ResizeObserver(() => {
    if (atBottom) toBottom()
    measureSoon()
  })
  resized.observe(el)
  changed = new MutationObserver(measureSoon)
  changed.observe(el, { childList: true, subtree: true, attributes: true, characterData: true })
  el.addEventListener('load', measureSoon, true)
  document.addEventListener('visibilitychange', onFront)
  window.addEventListener('focus', onFront)
  window.addEventListener('pageshow', onFront)
  window.addEventListener('blur', onBlur)
  narrowQuery?.addEventListener('change', onNarrow)
  setThreadPane({ place: currentPlace, restore })
  threadMounted()
  if (!land('instant')) toBottom()
  onFront()
})

onBeforeUnmount(() => {
  // Search and the account view unmount the thread; the reader is still where
  // they were when a hit in this conversation is chosen.
  leaveThread(state.activeId, currentPlace())
  setThreadPane(null)
  narrowQuery?.removeEventListener('change', onNarrow)
  window.removeEventListener('pointerup', onPointerUp)
  window.removeEventListener('pointercancel', onPointerUp)
  clearTimeout(readerTimer)
  cancelAnimationFrame(frame)
  resized?.disconnect()
  changed?.disconnect()
  scroller.value?.removeEventListener('load', measureSoon, true)
  document.removeEventListener('visibilitychange', onFront)
  window.removeEventListener('focus', onFront)
  window.removeEventListener('pageshow', onFront)
  window.removeEventListener('blur', onBlur)
  setThreadShown(false)
})

// A jump made while the thread is on screen (a reply stub) scrolls to it.
watch(
  () => state.landing,
  async (id) => {
    if (!id) return
    await nextTick()
    land('smooth')
  },
)
</script>

<template>
  <section
    class="thread"
    @dragenter="threadDragEnter"
    @dragover="threadDragOver"
    @dragleave="threadDragLeave"
    @drop="threadDrop"
  >
    <header class="head">
      <h1 class="title">{{ title }}</h1>
      <!-- Quiet and factual, never the copper accent: this reads "cannot
           read this any more", not an alarm. -->
      <span v-if="otherDeactivated" class="deactivated-tag">DEACTIVATED</span>
      <!-- TLS, not E2E. D1 declines end-to-end encryption and names honesty
           about what the server can see as the mitigation, so the chip states
           the guarantee that actually holds: encrypted in transit. And TLS
           only where it is (CANT-221): the word is derived from the origin
           the session talks to, and over `http://` it reads CLEARTEXT, the
           same word the Flutter client shows for the same server.
           The first half branches on kind (CANT-248): a direct reads DIRECT,
           the rail's own word and the app's, because its count is always two
           and goes false the moment the other member is deactivated. Any
           other kind, the wire's `unknown` sentinel included, states the
           count: that is a fact the server sent, where DIRECT would claim a
           kind this build did not recognize. A `self` conversation reads
           JUST YOU (CANT-254): one member, which the server keeps; never
           E2E, and its last word is derived from the origin. -->
      <span class="members">{{ chip }}</span>
      <nav class="tools">
        <button>SEARCH</button>
        <button>FILES</button>
        <button>MEMBERS</button>
        <button>⋯</button>
      </nav>
    </header>

    <ConnectionBanner />

    <div class="stream-box">
    <div
      ref="scroller"
      class="stream scroll"
      tabindex="0"
      @scroll.passive="onScroll"
      @scrollend="onScrollEnd"
      @wheel.passive="onWheel"
      @keydown="onKeydown"
      @touchstart.passive="onTouchStart"
      @touchmove.passive="onTouchMove"
      @touchend.passive="onTouchEnd"
      @touchcancel.passive="onTouchEnd"
      @pointerdown="onPointerDown"
    >
      <template v-for="row in rows" :key="row.key">
        <div v-if="row.kind === 'date'" class="rule">
          <span class="rule-label">{{ row.label }}</span>
          <span class="rule-line" />
        </div>

        <div v-else-if="row.kind === 'unread'" class="rule unread">
          <span class="rule-label">{{ row.label }}</span>
          <span class="rule-line" />
        </div>

        <MessageRow
          v-else
          :data-message="row.message.id"
          :data-seq="isOutboxMessage(row.message) ? undefined : row.message.seq"
          :message="row.message"
          :previous="row.previous"
          :member-count="conversation.memberCount"
          :return-floats="returnFloats"
        />
      </template>

      <!-- CANT-36 §9: the browser has not granted persistence, and something
           here is unsent. A standing line in the tail, never a toast. -->
      <p v-if="persistNotice" class="persist-notice">{{ persistNotice }}</p>

      <!-- Deliberate call 10a: typing is the thread's own last row, in the
           message column — not a strip under the composer. The area you type
           in stays the bottom of the window, and the indicator appears
           exactly where the message will. -->
      <div v-if="typing" class="typing">
        <div class="typing-gutter" />
        <div class="typing-line">
          <span class="live" />
          <span class="names">{{ typing }}</span>
          <span class="dots">
            <i /><i /><i />
          </span>
        </div>
      </div>
    </div>

      <!-- CANT-474, canvas 12 NEW-01 and NEW-02 (M-NEW-01, M-NEW-02 narrow):
           shown only while something from somebody else is below the screen.
           It appears and leaves in place: no transition and no motion. Only
           the new-message pill is filled. -->
      <div v-if="below || floatingReturn" class="pills">
        <button
          v-if="floatingReturn"
          type="button"
          class="pill return-pill"
          :class="{ alone: !below }"
          @click="pressReturn()"
        >
          ↓ BACK TO {{ clock(floatingReturn.at) }}
        </button>
        <button
          v-if="below"
          type="button"
          class="pill new-pill"
          :aria-label="`${below.count} new ${below.count === 1 ? 'message' : 'messages'} below, go to the first`"
          @click="goToFirstNew"
        >
          ↓ {{ below.count }} NEW
        </button>
      </div>

      <!-- CANT-355, canvas 08 ATT-05: shown while a file drag is over the pane.
           Outline text.meta and a surface.raised fill at low opacity, so the
           conversation stays readable under it; the label chip is the one
           opaque thing. It appears and leaves instantly: no transition, no
           motion, no accent. pointer-events are off, so it never takes a drag
           event from the pane. A drop anywhere in the pane attaches. -->
      <template v-if="threadDropActive">
        <div class="drop-veil" aria-hidden="true" />
        <div class="drop-label" role="status"><span>DROP TO ATTACH</span></div>
      </template>
    </div>

    <Composer :conversation-name="title" />
  </section>
</template>

<style scoped>
.thread {
  /* CANT-280: a flex column, not a grid of four rows. The grid was written for
   * four children (header, banner, stream, composer) and ConnectionBanner
   * renders nothing while the connection is healthy, so auto-placement handed
   * the stream the `auto` row and the composer the `1fr` one: the composer
   * floated under the last message and moved as messages arrived. Here the
   * stream is `flex: 1` whatever else is present, so the composer is the last
   * thing in the column in every connection state. */
  display: flex;
  flex-direction: column;
  min-width: 0;
  overflow: hidden;
  background: var(--surface-base);

  /* CANT-389, canvas 10 WIDE-A: the header, the thread and the composer share
   * one column, 72 gutter + 16 + 74ch + 16 + 96 status, centered in the pane.
   * `--col-edge` is the margin each side of it: nothing until the pane is wider
   * than the column, so below that the column fills the pane and there is no
   * breakpoint. `--col-gap` is the same without the floor: the title reaches the
   * text edge only once the margin is wide enough to put it there. Each of the three is a direct child of this pane, so the
   * percentage reads the pane's width. A layout measure, not a design token. */
  --col-w: 1000px;
  --col-gap: calc((100% - var(--col-w)) / 2);
  --col-edge: max(0px, var(--col-gap));
}

.head {
  flex: none;
  height: 52px;
  display: flex;
  gap: 14px;
  align-items: center;
  /* The title sits on the text edge, 88px into the column; the actions end
   * where the status column ends. Narrower than the column, as it was. */
  padding: 0 calc(var(--col-edge) + var(--s6)) 0
    max(var(--s6), calc(var(--col-gap) + var(--gutter-w) + var(--s4)));
  background: var(--surface-rail);
  border-bottom: 1px solid var(--line-hair);
}

.title {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  color: var(--text-primary);
}

.members {
  font: var(--type-label);
  font-size: 10.5px;
  letter-spacing: 0.08em;
  color: var(--text-meta);
}

/* CANT-138: dimmed, not alarmed — the copper accent is spoken for. */
.deactivated-tag {
  font: var(--type-label);
  font-size: 9.5px;
  letter-spacing: 0.1em;
  color: var(--text-dim);
}

.tools {
  display: flex;
  gap: 18px;
  margin-left: auto;
}

.tools button {
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-meta);
}
.tools button:hover {
  color: var(--text-primary);
}

.thread > :deep(.banner),
.thread > :deep(.composer) {
  flex: none;
}

/* CANT-355: the box the overlay is positioned against. The stream keeps its
 * own flex and scroll; the composer stays the last thing in the column. */
.stream-box {
  position: relative;
  flex: 1 1 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.stream {
  flex: 1 1 0;
  min-height: 0;
  /* The scroller stays the pane's full width so its scrollbar stays at the
   * pane's edge; the rows are what the column holds. */
  padding: 10px var(--col-edge) 0;
}
/* The pane clips an outline drawn outside the stream, so it is drawn inside. */
.stream:focus-visible {
  outline-offset: -1px;
}

/* NEW-01: one row, 12px above the composer, over the thread. */
.pills {
  position: absolute;
  left: 0;
  right: 0;
  bottom: 12px;
  display: flex;
  justify-content: center;
  gap: var(--s2);
  pointer-events: none;
}
.pill {
  pointer-events: auto;
  font: var(--type-label);
  font-size: 10px;
  letter-spacing: 0.1em;
  font-variant-numeric: tabular-nums;
}
.new-pill {
  padding: 7px 14px;
  font-weight: 500;
  color: var(--on-accent);
  background: var(--accent-wire);
}
.return-pill {
  padding: 6px 14px;
  color: var(--accent-wire);
  background: var(--surface-rail);
  border: 1px solid var(--line-edge);
}
/* M14: alone, it is the pill M14 draws, filled; beside ↓ N NEW only that is. */
.return-pill.alone {
  padding: 7px 14px;
  font-weight: 500;
  color: var(--on-accent);
  background: var(--accent-wire);
  border-color: var(--accent-wire);
}

/* ATT-05: inset 12px 24px, 1px text.meta outline. The fill is local to this
 * overlay (no new shared token): surface.raised at half strength. */
.drop-veil,
.drop-label {
  position: absolute;
  inset: 12px 24px;
  pointer-events: none;
}
.drop-veil {
  border: 1px solid var(--text-meta);
  background: color-mix(in srgb, var(--surface-raised) 50%, transparent);
}
.drop-label {
  display: flex;
  align-items: center;
  justify-content: center;
}
.drop-label span {
  font: var(--type-label);
  font-size: 10px;
  letter-spacing: 0.14em;
  color: var(--text-secondary);
  background: var(--surface-base);
  border: 1px solid var(--line-hair);
  padding: 8px 14px;
}

.rule {
  display: grid;
  grid-template-columns: var(--gutter-w) 1fr;
  column-gap: var(--s4);
  align-items: center;
  margin: 4px 0 12px;
  padding-right: var(--s6);
}

.rule-label {
  font: var(--type-label);
  letter-spacing: 0.12em;
  color: var(--text-meta);
  text-align: right;
}

.rule-line {
  height: 1px;
  background: var(--line-hair);
}

.persist-notice {
  margin: 6px 0 0;
  padding: 0 var(--s6) 0 calc(var(--gutter-w) + var(--s4));
  font: var(--type-meta);
  font-size: 10.5px;
  color: var(--text-meta);
}

.typing {
  display: grid;
  grid-template-columns: var(--gutter-w) 1fr;
  column-gap: var(--s4);
  padding: 10px var(--s6) 2px 0;
}

.typing-line {
  display: flex;
  gap: 9px;
  align-items: center;
}

.live {
  display: block;
  flex: none;
  width: 7px;
  height: 7px;
  background: var(--accent-wire);
  animation: catPulse 1.4s ease-in-out infinite;
}

.names {
  font-size: 13px;
  color: var(--text-secondary);
}

.dots {
  display: flex;
  gap: 3px;
  align-items: center;
}

.dots i {
  display: block;
  width: 3px;
  height: 3px;
  background: var(--text-meta);
  animation: catPulse 1.2s ease-in-out infinite;
}
.dots i:nth-child(2) {
  animation-delay: 0.2s;
}
.dots i:nth-child(3) {
  animation-delay: 0.4s;
}

.rule.unread {
  margin: 12px 0 10px;
}
.rule.unread .rule-label {
  color: var(--accent-wire);
}
.rule.unread .rule-line {
  background: var(--accent-rule);
}

@media (max-width: 900px) {
  .rule {
    grid-template-columns: auto 1fr;
    padding: 0 var(--s4);
  }
  .typing {
    grid-template-columns: 1fr;
    padding: 10px var(--s4) 2px;
  }
  .typing-gutter {
    display: none;
  }
  .persist-notice {
    padding: 0 var(--s4);
  }
  /* M-NEW: 44px tall, both of them. */
  .pill {
    height: 44px;
    padding: 0 var(--s4);
    font-weight: 500;
  }
  .head {
    padding: 0 var(--s4);
  }
  .tools {
    gap: 12px;
  }
}
</style>
