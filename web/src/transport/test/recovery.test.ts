/* CANT-391: a tab left open recovers without a refresh — through a network
 * drop, a sleep, and a socket that opened and then never said anything. The
 * lapsed edge session is edge.test.ts. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { bootstrapPage, flush, ready, rig } from './harness'

test('CANT-391 · a socket that opens and never answers the hello is given up on and redialed', async () => {
  const r = rig()
  r.sync.answer = (req) => bootstrapPage(req.after)
  r.t.start()
  await flush()
  const silent = r.net.last
  silent.open()

  // RETRY NOW has no wait to cut short while this socket is held.
  r.t.retryNow()
  await r.clock.advance(31_000)
  assert.ok(silent.closedByClient, 'the silent socket was closed')
  assert.notEqual(r.net.last, silent, 'and another was dialed')
  const s = await r.connect()
  assert.equal(r.t.status().ready, true)
  assert.equal(s.closedByClient, null)
})

test('CANT-391 · frames before ready restart that deadline, so a long replay is not severed', async () => {
  const r = rig()
  r.t.start()
  await flush()
  const s = r.net.last
  s.open()
  for (let i = 1; i <= 4; i++) {
    await r.clock.advance(20_000)
    s.frame({ type: 'ping', id: `p${i}` })
    await flush()
  }
  assert.equal(s.closedByClient, null)
  s.frame(ready())
  await r.clock.advance(31_000)
  assert.equal(s.closedByClient, null, 'ready ends the deadline; the heartbeat takes over')
})

test('CANT-391 · a network drop: offline for minutes, then online', async () => {
  const r = rig()
  r.sync.answer = (req) => bootstrapPage(req.after)
  r.t.start()
  const first = await r.connect()
  first.serverClose(1006)
  for (let i = 0; i < 40; i++) {
    await r.clock.advance(6_000)
    r.net.last.fail()
  }
  r.lifecycle.emit('online')
  await r.clock.advance(6_000)
  await r.connect()
  assert.equal(r.t.status().ready, true)
})

test('CANT-391 · a sleep over a socket that died quietly: severed and redialed', async () => {
  const r = rig()
  r.sync.answer = (req) => bootstrapPage(req.after)
  r.t.start()
  const first = await r.connect()
  r.clock.jump(8 * 3_600_000)
  r.lifecycle.emit('visible')
  // Two unanswered pings at the announced 35 s cadence.
  await r.clock.advance(3 * 35_000)
  assert.ok(first.closedByClient, 'the dead socket was severed')
  await r.connect()
  assert.equal(r.t.status().ready, true)
})
