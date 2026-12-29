/* CANT-368 ruling 2: a changed pair ends the wait. `../pairchange.ts` is the
 * rule; each test is named after the internal/client/pair_change_test.go case
 * it ports. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createTransport, manualLifecycle, type Transport } from '../index'
import { BACKOFF_MAX_MS, BACKOFF_MIN_MS, JITTER_FLOOR } from '../backoff'
import type { StoredCredential } from '../credential-store'
import {
  BASE, advanceUntil, credRig, padToken, type CredRig, type CredRigOptions,
} from './credential-harness'
import { flush, minDraw, ready, type FakeSocket } from './harness'

const HOUR = 3600_000
/** What `minDraw` takes of a nominal wait. */
const DRAW = JITTER_FLOOR
const MIN = BACKOFF_MIN_MS
const MAX = BACKOFF_MAX_MS

/** Requests sent before `until`, by path. */
function sent(r: CredRig, until: number): Record<string, number> {
  const out: Record<string, number> = { '/ws': 0, '/sync': 0, '/refresh': 0 }
  for (const q of r.net.tape) if (q.at < until) out[q.path]++
  return out
}

// --- the scripts the rule must not move --------------------------------------

test('TestARefusedHourSendsWhatItSentBefore', async (tt) => {
  const r = credRig({ dead: ['/refresh'] })
  const until = r.clock.now() + HOUR
  const { t } = r.transport()
  t.start()
  await r.clock.advance(HOUR)
  t.stop()
  const got = sent(r, until)
  tt.diagnostic(JSON.stringify(got))
  assert.deepEqual(got, { '/ws': 1, '/sync': 11, '/refresh': 11 })
  assert.equal(t.status().stats.dialsOnPairChange, 0, 'no rotation, so the rule ends nothing')
})

test('TestEightHoursOfADeadNetworkSendsWhatItSentBefore', async (tt) => {
  const span = 8 * HOUR
  const r = credRig()
  const until = r.clock.now() + span
  r.net.deadUntil = until
  for (const p of ['/ws', '/sync', '/refresh']) r.net.deadUntilPaths.add(p)
  const { t } = r.transport()
  t.start()
  await r.clock.advance(span)
  t.stop()
  const got = sent(r, until)
  tt.diagnostic(JSON.stringify(got))
  assert.deepEqual(got, { '/ws': 7204, '/sync': 7204, '/refresh': 1 })
  assert.equal(t.status().stats.dialsOnPairChange, 0)
  assert.equal(t.status().stats.syncsWithheld, 0)
})

// --- the rule ------------------------------------------------------------------

// NONE OF THE TESTS BELOW ADVANCES THE CLOCK PAST A PENDING BACKOFF UNLESS IT
// SAYS SO: `jump` moves the wall clock and runs no timer, so a wait that is
// waited out never ends and the test fails.

/** A device whose pair has ten minutes left: nothing is due until `rotate`. */
const fresh = (c: StoredCredential): StoredCredential => ({ ...c, accessExpiresAt: c.accessExpiresAt - 10_000 + 600_000 })
const liveRig = (o: CredRigOptions = {}) => credRig({ accessLive: true, cred: fresh, ...o })

/** Makes the pair due and refreshes it, as any explicit caller would. */
async function rotate(r: CredRig, refresh: () => Promise<unknown>): Promise<void> {
  r.clock.jump(9.5 * 60_000)
  await refresh()
  await flush()
}

/** Every upgrade's token, unpadded. */
const upgraded = (r: CredRig) => r.net.on('/ws').map((q) => q.token.replace(/_+$/, ''))
const lastPage = (r: CredRig) => r.net.on('/sync').at(-1)!.token

/** The server's answer to each upgrade is the test's to give. */
function byHand(r: CredRig): { sockets: FakeSocket[]; automatic(): void } {
  const auto = r.net.sockets.onDial
  const sockets: FakeSocket[] = []
  r.net.sockets.onDial = (s) => {
    r.net.tape.push({ path: '/ws', token: s.protocols.at(-1)!.slice('catenary.token.'.length), proposal: '', at: r.clock.now() })
    sockets.push(s)
  }
  return { sockets, automatic: () => void (r.net.sockets.onDial = auto) }
}

const outcomes = async (t: Transport) => {
  await flush()
  return t.status()
}

test('TestASuccessfulRefreshSendsTheNextDialAtOnce', async () => {
  const r = liveRig({ dropFirst: { '/ws': 1 } })
  const { t } = r.transport()
  t.start()
  await flush()
  assert.equal(t.status().stats.dials, 1)
  assert.ok(t.status().nextDialAt !== null, 'a backoff is pending')
  await rotate(r, () => t.refreshIfDue())
  const s = await outcomes(t)
  assert.deepEqual(upgraded(r), ['access-0', 'access-1'])
  assert.ok(s.ready)
  assert.equal(s.stats.dialsOnPairChange, 1)
  t.stop()
})

test('TestAnotherContextsRotationSendsTheNextDialOnceItIsFound', async () => {
  const r = liveRig({ dropFirst: { '/ws': 1 } })
  const { t } = r.transport()
  t.start()
  await flush()
  const other = r.layer()
  await rotate(r, () => other.attemptIfDue())
  assert.deepEqual(upgraded(r), ['access-0'], 'nothing has told this context yet')
  t.catchUp()
  await flush()
  assert.deepEqual(upgraded(r), ['access-0', 'access-1'])
  assert.equal(t.status().stats.dialsOnPairChange, 1)
  t.stop()
})

test('TestASuccessfulRefreshEndsTheRefusedPollAtOnce', async () => {
  const r = liveRig({ dead: ['/refresh'] })
  r.net.refuseSync = () => r.net.family.minted === 0
  r.net.refuseWs = () => r.net.family.minted === 0
  const { t } = r.transport()
  t.start()
  await advanceUntil(r.clock, () => {
    const s = t.status()
    return s.stats.dialsWithheld >= 1 && s.stats.syncsWithheld >= 1
  }, 'both waits to be parked', 100, 60_000)
  r.net.dead.delete('/refresh')
  const { dials, dialsOnPairChange } = t.status().stats
  const syncs = r.net.count('/sync')
  await rotate(r, () => t.refreshIfDue())
  const s = await outcomes(t)
  const held = (await r.held()).accessToken
  assert.ok(s.ready && s.caughtUp)
  assert.equal(s.stats.dials, dials + 1)
  assert.equal(r.net.on('/ws').at(-1)!.token, held)
  assert.ok(r.net.count('/sync') > syncs, 'the held /sync goes out too')
  assert.equal(lastPage(r), held)
  assert.equal(s.stats.dialsOnPairChange, dialsOnPairChange + 1, 'the dial wait and not the /sync’s')
  t.stop()
})

test('TestARotationDuringTheDialLeavesNoWaitAfterIt', async () => {
  const r = liveRig()
  const hand = byHand(r)
  const { t } = r.transport()
  t.start()
  await flush()
  assert.equal(hand.sockets.length, 1)
  await rotate(r, () => t.refreshIfDue())
  t.catchUp()
  await flush()
  assert.equal(lastPage(r), padToken('access-1'), 'a /sync has gone out with the new token')
  assert.equal(hand.sockets.length, 1)
  hand.automatic()
  hand.sockets[0].fail()
  const s = await outcomes(t)
  assert.deepEqual(upgraded(r), ['access-0', 'access-1'])
  assert.ok(s.ready)
  assert.equal(s.stats.dialsOnPairChange, 1)
  t.stop()
})

test('TestAnOpenedSessionKeepsItsBackoffAfterARotation', async (tc) => {
  const cases: [string, (s: FakeSocket) => void, (s: FakeSocket) => void, number][] = [
    ['after ready', (s) => (s.open(), s.frame(ready())), (s) => s.serverClose(1006), MIN],
    ['without reaching ready', (s) => s.open(), (s) => s.serverClose(1006), MIN],
    [
      'with error{internal}',
      (s) => s.open(),
      (s) => (s.frame({ type: 'error', code: 'internal', message: 'x', retryable: true }), s.serverClose(1008)),
      MAX,
    ],
  ]
  for (const [name, up, end, nominal] of cases) {
    await tc.test(name, async () => {
      const r = liveRig()
      const hand = byHand(r)
      const { t } = r.transport()
      t.start()
      await flush()
      up(hand.sockets[0])
      await flush()
      await rotate(r, () => t.refreshIfDue())
      assert.equal(hand.sockets.length, 1, 'a rotation with the socket up dials nothing')
      end(hand.sockets[0])
      const s = await outcomes(t)
      assert.equal(hand.sockets.length, 1, 'the backoff is waited')
      assert.equal(s.nextDialAt! - r.clock.now(), nominal * DRAW)
      assert.equal(s.stats.dialsOnPairChange, 0)
      t.stop()
    })
  }
})

test('TestARefusedPollAfterARotatedSessionDoesNotSpin', async () => {
  const r = liveRig()
  const { t } = r.transport()
  t.start()
  await flush()
  assert.ok(t.status().ready)
  await rotate(r, () => t.refreshIfDue())
  r.net.refuseSync = () => true
  r.net.dead.add('/refresh')
  t.catchUp()
  await flush()
  assert.ok(t.status().tokenRefused && t.status().stats.chainLength === 1, 'B refused and its refresh held')
  for (const s of r.net.open) if (s.isOpen) s.serverClose(1006)
  await advanceUntil(r.clock, () => t.status().stats.dialsWithheld >= 1, 'the refused dial poll', 100, 60_000)
  const before = t.status().stats.dialsWithheld
  await r.clock.advance(60 * MAX)
  const s = t.status().stats
  assert.ok(s.dialsWithheld - before <= 60, `dialsWithheld rose by ${s.dialsWithheld - before} in 60 dial intervals`)
  assert.deepEqual(upgraded(r), ['access-0'])
  assert.equal(s.dialsOnPairChange, 0)
  t.stop()
})

test('TestAChangedPairSendsNothingInATerminalStateOrTheEdge', async (tc) => {
  const ended: [string, (t: Transport, r: CredRig) => void][] = [
    ['terminal', (_, r) => r.net.open[0].serverClose(4001)],
    ['edge', (t) => t.edgeAuthRequired()],
  ]
  for (const [name, stop] of ended) {
    await tc.test(name, async () => {
      const r = liveRig()
      const t = createTransport({
        baseUrl: BASE, credential: r.c, clientVersion: '0.0.0-test', WebSocket: r.net.sockets.WebSocket,
        fetch: r.net.fetch, now: r.clock.now, timers: r.clock, random: minDraw, lifecycle: manualLifecycle(),
        logger: r.logger,
        edgePage: { visible: () => false, online: () => false, lastReload: () => null, reload: () => {} },
      })
      t.start()
      await flush()
      assert.ok(t.status().ready)
      stop(t, r)
      await flush()
      const [dials, pages] = [r.net.count('/ws'), r.net.count('/sync')]
      await rotate(r, () => r.c.attemptIfDue())
      assert.equal(r.c.heldToken(), padToken('access-1'), 'the pair did change')
      await r.clock.advance(HOUR)
      assert.deepEqual([r.net.count('/ws'), r.net.count('/sync')], [dials, pages])
      assert.equal(t.status().stats.dialsOnPairChange, 0)
      t.stop()
    })
  }
})

test('TestADialSentEarlyAdvancesTheRamp', async () => {
  const r = liveRig({ dropFirst: { '/ws': 3 } })
  const { t } = r.transport()
  t.start()
  await flush()
  const nominal = () => (t.status().nextDialAt! - r.clock.now()) / DRAW
  assert.equal(nominal(), MIN)
  await r.clock.advance(MIN * DRAW) // waited out; the second dial fails too
  assert.equal(nominal(), 2 * MIN)
  await rotate(r, () => t.refreshIfDue()) // and the rule ends this one
  assert.equal(r.net.count('/ws'), 3)
  assert.equal(nominal(), 4 * MIN)
  assert.equal(t.status().stats.dialsOnPairChange, 1)
  t.stop()
})
