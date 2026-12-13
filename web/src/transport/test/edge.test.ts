/* CANT-400: an edge sign-in wall in front of Catenary. The redirect is a fake
 * `opaqueredirect`, which is what a browser hands back for a redirect a request
 * asked not to follow. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryCredentialStore } from '../credential-store'
import {
  EDGE_RELOAD_MIN_INTERVAL_MS, edgeReloadUrl, stripEdgeParam, type EdgePage,
} from '../edge'
import { createRefreshingCredential } from '../refresh'
import { connectionInfo } from '../status'
import { DEVICE, ME, TOKEN, bootstrapPage, flush, rig, type Rig } from './harness'

const redirect = () => ({ type: 'opaqueredirect', status: 0, ok: false, text: async () => '' }) as unknown as Response

function fakePage() {
  const p = {
    isVisible: true,
    isOnline: true,
    last: null as number | null,
    reloads: [] as number[],
    visible: () => p.isVisible,
    online: () => p.isOnline,
    lastReload: () => p.last,
    reload: (now: number) => {
      p.reloads.push(now)
      p.last = now
    },
  }
  return p satisfies EdgePage
}

/** A rig whose `/sync` is redirected while `walled.on`. */
function walledRig(page: EdgePage) {
  const walled = { on: true, redirects: [] as (RequestInit | undefined)[] }
  let r!: Rig
  const fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    if (!walled.on) return r.sync.fetch(input, init)
    walled.redirects.push(init)
    return redirect()
  }) as typeof globalThis.fetch
  r = rig({ config: { fetch, edgePage: page } })
  r.sync.answer = (req) => bootstrapPage(req.after)
  return { r, walled }
}

test('CANT-400 · a redirected /sync stops the dialing and navigates once, inside its interval', async () => {
  const page = fakePage()
  const { r, walled } = walledRig(page)
  r.t.start()
  await flush()

  assert.equal(walled.redirects[0]?.redirect, 'manual')
  assert.equal(r.t.status().edgeAuth, true)
  assert.equal(r.t.status().terminal.kind, 'none', 'not a terminal: the credential was not refused')
  assert.equal(page.reloads.length, 1, 'the tab is visible: it navigates at once')

  const dials = r.net.sockets.length
  const requests = walled.redirects.length
  await r.clock.advance(60_000)
  assert.equal(r.net.sockets.length, dials, 'no further dial')
  assert.equal(walled.redirects.length, requests, 'no further request')

  r.lifecycle.emit('visible')
  r.lifecycle.emit('online')
  await flush()
  assert.equal(page.reloads.length, 1, 'not again inside the interval')

  // The waiting is the banner's countdown, and never a fresh connect.
  const info = connectionInfo(r.t.status(), { now: r.clock.now() })
  assert.equal(info.state, 'reconnecting')
  assert.equal(info.retryInSec, (EDGE_RELOAD_MIN_INTERVAL_MS - 60_000) / 1000)

  await r.clock.advance(EDGE_RELOAD_MIN_INTERVAL_MS - 60_000)
  assert.equal(page.reloads.length, 2, 'once the interval has passed')
})

test('CANT-400 · a hidden tab navigates when it becomes visible, and an offline one when it is back online', async () => {
  const page = fakePage()
  page.isVisible = false
  const { r } = walledRig(page)
  r.t.start()
  await flush()
  assert.equal(r.t.status().edgeAuth, true)
  assert.equal(page.reloads.length, 0)

  page.isVisible = true
  page.isOnline = false
  r.lifecycle.emit('visible')
  assert.equal(page.reloads.length, 0, 'offline: a navigation would replace the app with an error page')
  page.isOnline = true
  r.lifecycle.emit('online')
  assert.equal(page.reloads.length, 1)
})

test('CANT-400 · RETRY NOW navigates whatever the interval says; stop() disarms', async () => {
  const page = fakePage()
  page.last = null
  const { r } = walledRig(page)
  r.t.start()
  await flush()
  assert.equal(page.reloads.length, 1)
  r.t.retryNow()
  assert.equal(page.reloads.length, 2)

  r.t.stop()
  await r.clock.advance(EDGE_RELOAD_MIN_INTERVAL_MS * 2)
  r.lifecycle.emit('visible')
  assert.equal(page.reloads.length, 2)
  r.t.start()
  await flush()
  assert.equal(r.net.sockets.length <= 1, true, 'a transport that met the wall does not start again')
})

test('CANT-400 · a redirected /refresh is the same state, and the credential is neither refused nor walked', async () => {
  const page = fakePage()
  const now = Date.UTC(2026, 8, 29, 12, 0, 0)
  const store = new MemoryCredentialStore({
    userId: ME, deviceId: DEVICE, accessToken: TOKEN, accessExpiresAt: now - 1000,
    refreshToken: 'r0', refreshExpiresAt: now + 86_400_000, accessIssuedAt: null, clockOffsetMs: 0,
    chain: [], lastSentAt: null,
  })
  let refreshes = 0
  let clockNow = () => now
  const fetch = (async () => {
    refreshes++
    return redirect()
  }) as typeof globalThis.fetch
  const credential = createRefreshingCredential({
    baseUrl: 'http://catenary.test', store, fetch, now: () => clockNow(), logger: { info() {}, warn() {} },
  })
  const r = rig({ config: { credential, edgePage: page } })
  clockNow = r.clock.now
  r.sync.answer = () => ({ status: 503, body: '' })
  r.t.start()
  await flush(10)

  assert.equal(r.t.status().edgeAuth, true)
  assert.equal(r.t.status().terminal.kind, 'none')
  assert.equal(r.t.status().tokenRefused, false)
  assert.equal(refreshes, 1, 'one refresh met the wall, and no walk back followed it')
  assert.equal(r.net.sockets.length, 0, 'nothing was dialed')
})

test('CANT-400 · the edge stamp: added to the URL with its fragment, and stripped on arrival', () => {
  const at = { pathname: '/', search: '?a=1', hash: '#/c/abc' }
  assert.equal(edgeReloadUrl(at, 42), '/?a=1&edge=42#/c/abc')
  const replaced: string[] = []
  stripEdgeParam(
    { pathname: '/', search: '?a=1&edge=42', hash: '#/c/abc' },
    { state: null, replaceState: (_s, _t, url) => void replaced.push(String(url)) },
  )
  assert.deepEqual(replaced, ['/?a=1#/c/abc'])
})
