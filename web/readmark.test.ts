/* What gets marked read, when `read` is sent, the badge and the "N NEW" rule
 * (CANT-454), under node:test.
 *
 * THE TABLE FIRST: every case of schema/vectors/read-mark.json, run against
 * `@/readmark` as its `note` says to run one. The Dart client runs the same
 * file (CANT-455). Then the store's half: the badge after a visit, the open
 * row, and the follow-or-hold decision. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import {
  ReadMarks,
  followsArrival,
  notReached,
  type LinkState,
  type NewRule,
  type ReadMessage,
  type ReadRecord,
} from '@/readmark'
import { jumpTo, railBadge, select, setThreadShown, state, unreadCount } from '@/store'
import type { Conversation } from '@/wire/generated'
import type { Message } from '@/client-types'

interface WireMessage { seq: number; by: string }
interface WireRecord { first_unread_seq?: number; head_seq: number }
interface Step {
  at: number
  open?: true
  open_other?: true
  leave?: true
  shown?: boolean
  front?: boolean
  visible?: number[]
  outbox_visible?: true
  messages?: WireMessage[]
  page?: WireRecord & { messages?: WireMessage[] }
  ready?: boolean
  refused?: boolean
  catching_up?: true
  caught_up?: true
  wipe?: true
  expect?: { badge: number; rule: NewRule | null; sent: number[] }
}
interface Case {
  name: string
  given: WireRecord & { ready: boolean; messages: WireMessage[] }
  steps: Step[]
}

const table = JSON.parse(
  readFileSync(resolve(process.cwd(), '..', 'schema', 'vectors', 'read-mark.json'), 'utf8'),
) as { cases: Case[] }

const CONVERSATION = 'c'
/** `open_other`'s: no record, and nothing held. */
const OTHER_CONVERSATION = 'd'

const record = (r: WireRecord): ReadRecord => ({ firstUnreadSeq: r.first_unread_seq, headSeq: r.head_seq })

function run(c: Case) {
  let clock = 0
  let nextTimer = 0
  const timers = new Map<number, { due: number; fn: () => void }>()
  const link = { ready: c.given.ready, refused: false, pending: false }
  let held: ReadRecord | undefined = record(c.given)
  const messages = new Map<number, ReadMessage>()
  const add = (list: WireMessage[] = []) => {
    for (const m of list) messages.set(m.seq, { seq: m.seq, authorId: m.by })
  }
  add(c.given.messages)
  const sent: number[] = []
  const status = (): LinkState => ({ ready: link.ready, caughtUp: !link.pending, tokenRefused: link.refused })

  const marks: ReadMarks = new ReadMarks({
    held: (id) =>
      id === CONVERSATION
        ? { record: held, messages: [...messages.values()], me: 'me' }
        : { record: undefined, messages: [], me: 'me' },
    link: status,
    catchUp: () => {
      if (link.refused) return
      link.pending = true
      marks.linkChanged()
    },
    send: (id, upToSeq) => {
      assert.equal(id, CONVERSATION)
      sent.push(upToSeq)
    },
    now: () => clock,
    setTimeout: (fn, ms) => {
      timers.set(++nextTimer, { due: clock + ms, fn })
      return nextTimer
    },
    clearTimeout: (h) => void timers.delete(h as number),
    changed: () => {},
  })
  marks.setFront(true)
  marks.linkChanged()

  /** Fire everything due at or before `until`, in due order. */
  const advance = (until: number) => {
    for (;;) {
      const next = [...timers].filter(([, t]) => t.due <= until).sort((a, b) => a[1].due - b[1].due)[0]
      if (!next) break
      timers.delete(next[0])
      clock = next[1].due
      next[1].fn()
    }
    clock = until
  }

  for (const [i, step] of c.steps.entries()) {
    advance(step.at)
    const { at: _, outbox_visible: __, ...rest } = step
    const kinds = Object.keys(rest)
    assert.equal(kinds.length, 1, `step ${i} is one thing: ${kinds.join()}`)
    switch (kinds[0]) {
      case 'open':
        marks.setShown(true)
        marks.open(CONVERSATION)
        break
      case 'open_other':
        marks.setShown(true)
        marks.open(OTHER_CONVERSATION)
        break
      case 'leave':
        marks.leave()
        break
      case 'shown':
        marks.setShown(step.shown!)
        break
      case 'front':
        marks.setFront(step.front!)
        break
      case 'visible':
        // An outbox entry has no seq, so it is never among them.
        marks.setVisible(CONVERSATION, step.visible!)
        break
      case 'messages':
        add(step.messages)
        marks.heldChanged()
        break
      case 'page': {
        const { messages: more, ...next } = step.page!
        held = record(next)
        add(more)
        marks.heldChanged()
        break
      }
      case 'ready':
        link.ready = step.ready!
        if (step.ready) link.pending = true
        marks.linkChanged()
        break
      case 'refused':
        link.refused = step.refused!
        marks.linkChanged()
        break
      case 'catching_up':
        link.pending = true
        marks.linkChanged()
        break
      case 'caught_up':
        // A withheld ask never set `pending`.
        link.pending = false
        marks.linkChanged()
        break
      case 'wipe':
        held = undefined
        messages.clear()
        marks.wipe()
        break
      case 'expect':
        assert.deepEqual(
          { badge: marks.badge(CONVERSATION), rule: marks.rule(CONVERSATION), sent },
          step.expect,
          `step ${i}, at ${step.at}`,
        )
        break
      default:
        assert.fail(`step ${i} is a kind this runner does not know: ${kinds[0]}`)
    }
  }
}

test('the table holds cases', () => assert.ok(table.cases.length >= 36, `${table.cases.length}`))
for (const c of table.cases) test(`read-mark: ${c.name}`, () => run(c))

/* ── what no row of the table covers ───────────────────────────────────── */

/** A settled visit, a catch-up it did not ask for, a page inside it that fills
 *  a hole and so advances the mark, and the session lost before it completes. */
function advancedByAPage(): Case {
  const record = { first_unread_seq: 8, head_seq: 12 }
  return {
    name: 'advanced by a page',
    given: { ready: true, ...record, messages: [8, 9, 11, 12].map((seq) => ({ seq, by: 'ann' })) },
    steps: [
      { at: 0, open: true },
      { at: 100, caught_up: true },
      { at: 100, visible: [11, 12] },
      { at: 4000, catching_up: true },
      { at: 4000, page: { ...record, messages: [{ seq: 10, by: 'ann' }] } },
      { at: 4000, ready: false },
      { at: 4000, ready: true },
      { at: 4000, caught_up: true },
      { at: 10000, expect: { badge: 0, rule: { before: 8, count: 5 }, sent: [9, 12, 12] } },
    ],
  }
}

test('a mark a page of one catch-up advanced is sent again if the session it went on was lost', () => run(advancedByAPage()))

/* ── the store's half ──────────────────────────────────────────────────── */

const ME = '00000000-0000-4000-8000-00000000000a'
const ANN = '00000000-0000-4000-8000-00000000000b'
const ROOM = '00000000-0000-4000-8000-0000000000c1'
const OTHER = '00000000-0000-4000-8000-0000000000c2'

const conversation = (id: string): Conversation => ({
  id,
  kind: 'group',
  name: id,
  memberCount: 2,
  muted: false,
  headSeq: 1,
})
const message = (seq: number, authorId = ANN): Message => ({
  id: `m${seq}`,
  seq,
  logSeq: seq,
  conversationId: ROOM,
  authorId,
  at: '2026-12-01T10:00:00Z',
  text: 'fixture',
  state: 'sent',
})

test('a message arriving in a conversation visited earlier and not on screen gets a rail badge', () => {
  state.me = ME
  state.conversations = [conversation(ROOM), conversation(OTHER)]
  state.messages = [message(1)]
  select(ROOM)
  select(OTHER)
  state.messages = [message(1), message(2)]
  assert.equal(railBadge(state.conversations[0]), 1)
})

test('the open row carries no badge while its thread is displayed, and counts once it is not', () => {
  state.me = ME
  state.conversations = [conversation(ROOM), conversation(OTHER)]
  state.messages = [message(1), message(2)]
  select(ROOM)
  setThreadShown(true)
  assert.equal(railBadge(state.conversations[0]), 0)
  assert.equal(unreadCount(state.conversations[0]), 1, 'the count itself is unmoved: nothing was in front')
  setThreadShown(false)
  assert.equal(railBadge(state.conversations[0]), 1)
})

test('follow or hold', () => {
  const theirs = [{ authorId: ANN }]
  assert.equal(followsArrival(false, theirs, ME), false, "somebody else's, not at the bottom: held")
  assert.equal(followsArrival(true, theirs, ME), true, 'at the bottom: followed')
  assert.equal(followsArrival(false, [{ authorId: ME }], ME), true, 'your own: followed')
})

test('the pill counts the messages from others past the furthest one reached, in order (CANT-474)', () => {
  const log = [
    { seq: 3, authorId: ANN },
    { seq: 1, authorId: ANN },
    { seq: 2, authorId: ME },
    { seq: 4, authorId: ME },
    { seq: 5, authorId: ANN },
  ]
  assert.deepEqual(notReached(log, ME, 1).map((m) => m.seq), [3, 5], 'your own are not counted')
  assert.deepEqual(notReached(log, ME, 3).map((m) => m.seq), [5], 'it goes down as they are reached')
  assert.deepEqual(notReached(log, ME, 5), [], 'and is gone at the bottom')
})

test('each jump asks the thread to scroll, the same message again included (CANT-481)', () => {
  state.me = ME
  state.conversations = [conversation(ROOM), conversation(OTHER)]
  state.messages = [message(1), message(2)]
  select(OTHER)
  jumpTo('m1')
  assert.deepEqual([state.activeId, state.view, state.landing], [ROOM, 'thread', 'm1'])
  state.landing = null // the thread takes it
  jumpTo('m1')
  assert.equal(state.landing, 'm1')
})
