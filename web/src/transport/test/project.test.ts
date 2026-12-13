/* CANT-35 criteria 31 and 16's adapter: the journal-to-Vue projection, and
 * `connectionInfo`. Neither has a Go counterpart; the Go client renders
 * nothing. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import type { Applied } from '../journal'
import { EMPTY_PROJECTION, project, projectApplied } from '../project'
import { connectionInfo, QUIET_MS, QUIET_RETRIES, emptyStats, type TransportStatus } from '../status'
import { NOT_TERMINAL } from '../terminal'
import { bootstrapPage, conversation, flush, message, messageFrame, page, ready, rig, user, uuid } from './harness'

test('criterion 31 · projectApplied over every Applied equals project over the final snapshot, at every step', async () => {
  const r = rig()
  let projected = EMPTY_PROJECTION
  const seen: Applied['source'][] = []
  r.t.onApply((a) => {
    projected = projectApplied(projected, a)
    seen.push(a.source)
  })
  const same = (why: string) => assert.deepEqual(projected, project(r.t.snapshot()), why)

  const C2 = uuid(104)
  const newcomer = uuid(270)
  let stage = 0
  r.sync.answer = (req) => {
    if (stage === 0) return bootstrapPage(3, [message(1), message(2), message(3)])
    if (stage === 1) return page({ logSeq: Math.max(req.after, 3) })
    // After the restore: a regrown log.
    return req.after === 0 ? bootstrapPage(2, [message(1, { id: uuid(4001) }), message(2, { id: uuid(4002) })]) : page({ logSeq: req.after })
  }
  r.t.start()
  const s = await r.connect()
  await flush()
  same('a page')
  stage = 1

  s.frame(messageFrame(message(4)))
  await flush()
  same('a live frame')

  s.frame(messageFrame({ ...message(2), readBy: 2, state: 'read' }))
  await flush()
  same('a re-emission replacing a held message')
  assert.equal(projected.messages.find((m) => m.id === message(2).id)?.readBy, 2)

  s.frame({ type: 'conversation', conversation: conversation(C2) })
  s.frame({ type: 'user', user: user(newcomer, 'New Person') })
  s.frame(messageFrame(message(5, { conversationId: C2, seq: 1, authorId: newcomer })))
  await flush()
  same('an introduction')
  assert.ok(projected.messages.some((m) => m.conversationId === C2))
  assert.equal(projected.users[newcomer]?.name, 'New Person')

  stage = 2
  s.frame(ready({ logSeq: 1 }))
  await flush()
  same('a wipe and a bootstrap')
  assert.ok(seen.includes('wipe'))
  assert.deepEqual(projected.messages.map((m) => m.id).sort(), [uuid(4001), uuid(4002)])
  assert.deepEqual(seen.filter((x) => x === 'page').length > 0 && seen.includes('live'), true)
})

test('criterion 31 · the projection is pure', () => {
  const a: Applied = {
    source: 'page', cursor: 1, messages: [message(1)], conversations: [conversation(uuid(100))], users: [user(uuid(1))],
    receipts: [], wiped: false,
  }
  const before = JSON.stringify(EMPTY_PROJECTION)
  const out = projectApplied(EMPTY_PROJECTION, a)
  assert.equal(JSON.stringify(EMPTY_PROJECTION), before, 'the input is not mutated')
  assert.deepEqual(projectApplied(EMPTY_PROJECTION, a), out, 'the same input gives the same output')
})

function status(extra: Partial<TransportStatus>): TransportStatus {
  return {
    terminal: NOT_TERMINAL, refreshHold: 'none', tokenRefused: false, nextRefreshAt: null, connected: false,
    ready: false, sessionId: null, heartbeatIntervalSec: null, missedPongLimit: null, caughtUp: true, cursor: null,
    attempt: 0, nextDialAt: null, stats: emptyStats(), messages: 0, wipes: 0, headSeqTotal: 0, journalError: null, edgeAuth: false, ...extra,
  }
}

test('criterion 16 · connectionInfo maps every transport state onto the banner\'s', () => {
  const now = 1_000_000
  assert.deepEqual(connectionInfo(status({ attempt: 3, nextDialAt: now + 4_100 }), { now }), {
    state: 'reconnecting', attempt: 3, retryInSec: 5, refreshHold: 'none', tokenRefused: false,
  })
  assert.equal(connectionInfo(status({ connected: true }), { now }).state, 'connecting', 'open, not yet ready, nothing failed')
  assert.equal(connectionInfo(status({ connected: true, stats: { ...emptyStats(), readys: 1 } }), { now }).state, 'reconnecting', 'a session was held')
  assert.equal(connectionInfo(status({ connected: true, ready: true, caughtUp: false }), { now }).state, 'resyncing')
  assert.equal(connectionInfo(status({ connected: true, ready: true, caughtUp: true }), { now }).state, 'live')
  assert.equal(connectionInfo(status({ ready: true }), { now, online: false }).state, 'offline')
  const t = connectionInfo(status({ terminal: { kind: 'credential', reason: 'refused' } }), { now, online: false })
  assert.deepEqual(t, {
    state: 'terminal', terminal: { kind: 'credential', reason: 'refused' }, refreshHold: 'none', tokenRefused: false,
  }, 'terminal wins over offline: neither terminal ends on a network change')
  assert.equal(connectionInfo(status({ terminal: { kind: 'protocol', reason: '4001' } }), { now }).terminal?.kind, 'protocol')
  const held = connectionInfo(status({ refreshHold: 'backoff', tokenRefused: true }), { now })
  assert.equal(held.refreshHold, 'backoff')
  assert.equal(held.tokenRefused, true)
})

test('CANT-37 · resync counts toward head_seq, never a spinner, and never a 0 / 0 claim', () => {
  const now = 1_000_000
  const resyncing = (extra: Partial<TransportStatus>) => status({ connected: true, ready: true, caughtUp: false, ...extra })

  // No page has landed yet: there is no target to count towards, so the
  // numbers stay absent rather than reading 0 / 0 — which would claim
  // "nothing to do" before this client has looked.
  const nothingYet = connectionInfo(resyncing({}), { now })
  assert.equal(nothingYet.state, 'resyncing')
  assert.equal(nothingYet.synced, undefined)
  assert.equal(nothingYet.total, undefined)

  // A client back from six hours offline: it already held 823 of what the
  // conversations touched so far say is a 1,000-message log.
  const partway = connectionInfo(resyncing({ messages: 823, headSeqTotal: 1000 }), { now })
  assert.equal(partway.synced, 823)
  assert.equal(partway.total, 1000)

  // A live frame for an already-held conversation can land between pages
  // without that conversation's head_seq catching up with it — only a page
  // is guaranteed to re-carry it. `synced` never passes `total` regardless.
  const skewed = connectionInfo(resyncing({ messages: 1001, headSeqTotal: 1000 }), { now })
  assert.equal(skewed.synced, 1000)
  assert.equal(skewed.total, 1000)

  // It reaches head_seq: caughtUp flips, and the numbers give way to 'live'.
  assert.equal(connectionInfo(status({ connected: true, ready: true, caughtUp: true, messages: 1000, headSeqTotal: 1000 }), { now }).state, 'live')
})

test('CANT-303 · not yet connected is not lost, and a real outage is lost at once', () => {
  const now = 1_000_000
  const first = connectionInfo(status({ attempt: 1, stats: { ...emptyStats(), dials: 1 } }), { now })
  assert.equal(first.state, 'connecting', 'the first dial in flight claims nothing')
  assert.equal(connectionInfo(status({}), { now }).state, 'connecting', 'before the first dial')
  const refused = connectionInfo(status({ attempt: 1, nextDialAt: now + 1_000, stats: { ...emptyStats(), dials: 1, dialErrors: 1 } }), { now })
  assert.equal(refused.state, 'reconnecting', 'a refused first dial shows the banner on the first status')
  assert.equal(refused.attempt, 1)
  const closed = connectionInfo(status({ attempt: 1, stats: { ...emptyStats(), dials: 1, closeStatuses: { 1001: 1 } } }), { now })
  assert.equal(closed.state, 'reconnecting', 'a socket that closed before ready is a failure')
  assert.equal(connectionInfo(status({ attempt: 2, stats: { ...emptyStats(), dials: 2 } }), { now }).state, 'reconnecting')
  assert.equal(connectionInfo(status({}), { now, online: false }).state, 'offline', 'offline still wins')
})

test('CANT-391 · connectionInfo stays quiet through the first retries of a drop, and not past them or the bound', () => {
  const now = 1_000_000
  const dropped = status({ attempt: QUIET_RETRIES, nextDialAt: now + 1_000, stats: { ...emptyStats(), readys: 1 } })
  assert.equal(connectionInfo(dropped, { now, downForMs: 2_000 }).state, 'connecting')
  assert.equal(connectionInfo({ ...dropped, attempt: QUIET_RETRIES + 1 }, { now, downForMs: 2_000 }).state, 'reconnecting')
  assert.equal(connectionInfo(dropped, { now, downForMs: QUIET_MS }).state, 'reconnecting', 'a hung dial counts no retries')
  assert.equal(connectionInfo({ ...dropped, edgeAuth: true }, { now, downForMs: 0 }).state, 'reconnecting')
  assert.equal(connectionInfo(dropped, { now, downForMs: 0, online: false }).state, 'offline')
})
