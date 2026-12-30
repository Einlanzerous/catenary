/* `npm run test:add-device` — CANT-430, "add a device" on the web.
 *
 * The criteria, web halves: ADDED FROM, NOTICE, EVERY CLIENT, NO LEAK, OFF
 * SWITCH and PASTE. The account layer runs over a scripted server, the box's
 * logic over its own seams with a mocked clock, and the two components are
 * server-rendered in the states the logic reaches.
 */

import { afterEach, beforeEach, mock, test } from 'node:test'
import assert from 'node:assert/strict'
import { createSSRApp, h } from 'vue'
import { renderToString } from '@vue/server-renderer'
import { accountState, configureAccount, loadDevices, login, mintDeviceToken, readDevices, type MintAnswer } from '@/account'
import { countdown, createAddDevice, type AddDeviceFlow } from '@/add-device'
import { acknowledgeDevices, checkForNewDevices, clearDeviceNotice, createReadyEdge, deviceNotice, noticeText } from '@/device-notice'
import { addedFromLine, enrollTokenFrom } from '@/devices'
import AddDevice from '@/components/AddDevice.vue'
import DeviceNotice from '@/components/DeviceNotice.vue'
import { MemoryCredentialStore } from '@/transport'
import type { Device } from '@/wire/generated'

const BASE = 'http://account.test'
const uuid = (n: number): string => `00000000-0000-4000-8000-${n.toString(16).padStart(12, '0')}`
const pad = (name: string): string => name + 'x'.repeat(43 - name.length)
const TOKEN = pad('MadeUpEnrollmentTokenForTests')
const LINK = `https://catenary.example/#enroll=${TOKEN}`
const SERVER_NOW = Date.parse('2030-01-01T00:00:00.000Z')

const minted = (over: Record<string, unknown> = {}) =>
  new Response(
    JSON.stringify({ enrollment_token: TOKEN, enrollment_expires_at: new Date(SERVER_NOW + 600_000).toISOString(), link: LINK, ...over }),
    { status: 200, headers: { Date: new Date(SERVER_NOW).toUTCString() } },
  )
const serverError = (status: number, extra: Record<string, unknown>) =>
  new Response(JSON.stringify({ type: 'error', code: 'rate_limited', message: 'no', retryable: true, ...extra }), { status })

const row = (n: number, name: string, extra: Partial<Record<string, unknown>> = {}) => ({
  id: uuid(n), name, created_at: '2029-01-01T00:00:00.000Z', ...extra,
})

/** A signed-in account over a scripted server. `calls` is `METHOD url`. */
async function signedIn(opts: { canAdd?: boolean; mint?: () => Response; devices?: unknown[] } = {}) {
  const s = { calls: [] as string[], bodies: [] as string[], canAdd: opts.canAdd, failIn: 0 }
  const store = new MemoryCredentialStore({
    userId: uuid(1), deviceId: uuid(10), accessToken: 'a', accessExpiresAt: Date.now() + 900_000, refreshToken: 'r',
    refreshExpiresAt: Date.now() + 86_400_000, accessIssuedAt: Date.now(), clockOffsetMs: 0, chain: [], lastSentAt: null,
  })
  const fetch = (async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = String(input)
    s.calls.push(`${init?.method ?? 'GET'} ${url}`)
    if (init?.body) s.bodies.push(String(init.body))
    if (url.endsWith('/devices/enrollment')) return (opts.mint ?? minted)()
    if (url.endsWith('/devices')) {
      // The second request from now: the background one.
      if (s.failIn > 0 && --s.failIn === 0) {
        return new Response('oops', { status: 503 })
      }
      return new Response(JSON.stringify({ devices: opts.devices ?? [row(10, 'Work laptop')], ...(s.canAdd === undefined ? {} : { can_add_device: s.canAdd }) }))
    }
    if (url.endsWith('/enroll')) return new Response('{}', { status: 401 })
    return new Response('not found', { status: 404 })
  }) as typeof globalThis.fetch
  configureAccount({ baseUrl: BASE, fetch, store })
  accountState.mode = 'sessions'
  await loadDevices()
  return s
}
const mints = (s: { calls: string[] }) => s.calls.filter((c) => c.endsWith('/devices/enrollment'))
const settle = () => new Promise((r) => setImmediate(r))

/** Every console line and every storage write made during a test. */
let written: string[] = []
const real = { log: console.log, info: console.info, warn: console.warn, error: console.error, debug: console.debug }
let flows: AddDeviceFlow[] = []
const flowOf = (...a: Parameters<typeof createAddDevice>) => {
  const f = createAddDevice(...a)
  flows.push(f)
  return f
}

class FakeStorage {
  map = new Map<string, string>()
  getItem(k: string) { return this.map.get(k) ?? null }
  setItem(k: string, v: string) { this.map.set(k, v); written.push(`storage ${k}=${v}`) }
}

beforeEach(() => {
  written = []
  for (const level of Object.keys(real) as Array<keyof typeof real>) {
    console[level] = (...args: unknown[]) => void written.push(args.map((a) => (a instanceof Error ? `${a.message} ${a.stack}` : JSON.stringify(a))).join(' '))
  }
})
afterEach(() => {
  Object.assign(console, real)
  for (const f of flows) f.dispose()
  flows = []
  mock.timers.reset()
  clearDeviceNotice()
  configureAccount()
})

/* ── PASTE ─────────────────────────────────────────────────────────────── */

test('PASTE: an invitation link gives its token, and anything else is left as typed', () => {
  assert.equal(enrollTokenFrom(LINK), TOKEN)
  assert.equal(enrollTokenFrom(`  http://localhost:8443#enroll=${TOKEN} \n`), TOKEN)
  assert.equal(enrollTokenFrom(`  ${TOKEN} `), TOKEN)
  for (const not of [
    `${LINK}/`, `https://catenary.example/x#enroll=${TOKEN}`, `https://catenary.example/?a=1#enroll=${TOKEN}`,
    `https://u@catenary.example/#enroll=${TOKEN}`, `ftp://catenary.example/#enroll=${TOKEN}`, 'https://catenary.example/#enroll=short',
    'hello',
  ]) assert.equal(enrollTokenFrom(not), not)
})

test('PASTE: login() sends the pasted link’s token to this server', async () => {
  const s = await signedIn()
  await login(LINK, 'Second browser')
  assert.ok(s.calls.includes(`POST ${BASE}/enroll`))
  assert.deepEqual(JSON.parse(s.bodies.at(-1)!), { enrollment_token: TOKEN, device_name: 'Second browser' })
})

/* ── OFF SWITCH and EVERY CLIENT ───────────────────────────────────────── */

test('OFF SWITCH: the list alone says whether to offer it, and nothing probes the route', async () => {
  const off = await signedIn()
  assert.equal(accountState.canAddDevice, false)
  const on = await signedIn({ canAdd: true })
  assert.equal(accountState.canAddDevice, true)
  on.canAdd = undefined
  await loadDevices()
  assert.equal(accountState.canAddDevice, false, 'a read that omits the field withdraws an earlier true')
  assert.deepEqual([...mints(off), ...mints(on)], [])
})

test('OFF SWITCH: a 405 or a 404 from a stale tap is not offered, and the list is re-read', async () => {
  for (const status of [405, 404]) {
    const s = await signedIn({ canAdd: true, mint: () => new Response('Method Not Allowed', { status }) })
    s.canAdd = undefined
    const reads = s.calls.length
    assert.deepEqual(await mintDeviceToken(), { kind: 'not-offered' })
    assert.equal(accountState.canAddDevice, false)
    await settle()
    assert.ok(s.calls.slice(reads).includes(`GET ${BASE}/devices`))
    assert.equal(accountState.canAddDevice, false)
  }
})

test('a background read that fails does not discard the load it overlapped', async () => {
  const s = await signedIn({ canAdd: true })
  accountState.devices = []
  const load = loadDevices()
  s.failIn = 2
  await assert.rejects(readDevices())
  await load
  assert.equal(accountState.devices.length, 1)
})

/* ── the mint's answers ────────────────────────────────────────────────── */

test('a mint answers the token, the link and the server’s own time left', async () => {
  // SERVER_NOW is years from this machine's clock: the life is still ten minutes,
  // less the second the `Date` header cannot say.
  await signedIn({ canAdd: true })
  assert.deepEqual(await mintDeviceToken(), { kind: 'made', token: TOKEN, link: LINK, lifeMs: 599_000 })
})

test('429 carries the server’s wait; other statuses their code; silence none', async () => {
  const cases: Array<[() => Response, MintAnswer]> = [
    [() => serverError(429, { retry_after_sec: 440 }), { kind: 'limited', retryAfterSec: 440 }],
    [() => new Response('slow down', { status: 429 }), { kind: 'failed', status: 429 }],
    [() => new Response('{"error":"a bot cannot add a device"}', { status: 403 }), { kind: 'failed', status: 403 }],
    [() => new Response('oops', { status: 503 }), { kind: 'failed', status: 503 }],
    [() => { throw new TypeError('fetch failed') }, { kind: 'failed', status: null }],
    // A token that fails the decoder: the error quotes it, so it is dropped unread.
    [() => minted({ enrollment_token: TOKEN + '!' }), { kind: 'failed', status: null }],
    [() => new Response('<html>captive portal</html>', { status: 200 }), { kind: 'failed', status: null }],
  ]
  for (const [mint, want] of cases) {
    await signedIn({ canAdd: true, mint })
    assert.deepEqual(await mintDeviceToken(), want)
  }
  assert.ok(!written.join('\n').includes(TOKEN))
})

/* ── the box ───────────────────────────────────────────────────────────── */

function fake(answers: MintAnswer[]) {
  mock.timers.enable({ apis: ['setInterval', 'setTimeout', 'Date'], now: 1_000_000 })
  const seen = { mints: 0, rereads: 0, copied: [] as string[], refuseCopy: false }
  const flow = flowOf({
    mint: async () => (seen.mints++, answers.shift()!),
    reread: () => void seen.rereads++,
    copy: async (text) => {
      if (seen.refuseCopy) throw new Error('denied')
      seen.copied.push(text)
    },
  })
  return { flow, seen }
}
const MADE: MintAnswer = { kind: 'made', token: TOKEN, link: LINK, lifeMs: 600_000 }
const holds = (flow: AddDeviceFlow) => JSON.stringify(flow.view).includes(TOKEN)

test('off while a token is being made: a second press mints nothing', async () => {
  const { flow, seen } = fake([MADE])
  const first = flow.make()
  assert.equal(flow.view.phase.kind, 'making')
  await Promise.all([first, flow.make()])
  assert.equal(seen.mints, 1)
  assert.equal(flow.view.phase.kind, 'made')
})

test('the countdown runs from the server’s life, and the credential leaves at zero', async () => {
  const { flow, seen } = fake([MADE])
  await flow.make()
  assert.equal(countdown(flow.view.left), '10:00')
  mock.timers.tick(19_000)
  assert.equal(countdown(flow.view.left), '9:41')
  mock.timers.tick(580_000)
  assert.ok(holds(flow))
  mock.timers.tick(1_000)
  assert.equal(flow.view.phase.kind, 'ran-out')
  assert.ok(!holds(flow))
  assert.equal(seen.rereads, 1)
})

test('HIDE takes it off the screen; leaving the view drops it, mid-request too', async () => {
  const { flow, seen } = fake([MADE, MADE, MADE])
  await flow.make()
  flow.hide()
  assert.equal(flow.view.phase.kind, 'idle')
  assert.ok(!holds(flow))
  assert.equal(seen.mints, 1, 'HIDE asks the server for nothing')
  await flow.make()
  flow.dispose()
  assert.ok(!holds(flow))

  const late = flowOf({ mint: async () => MADE })
  const pending = late.make()
  late.dispose()
  await pending
  assert.equal(late.view.phase.kind, 'idle')
  assert.ok(!holds(late))
})

test('the wait is retry_after_sec, the button stays off for it, then it is idle', async () => {
  const { flow, seen } = fake([{ kind: 'limited', retryAfterSec: 440 }])
  await flow.make()
  assert.equal(countdown(flow.view.left), '7:20')
  await flow.make()
  assert.equal(seen.mints, 1)
  mock.timers.tick(440_000)
  assert.equal(flow.view.phase.kind, 'idle')
})

test('COPY hands over exactly what is shown, says COPIED for 2 s, and never for a copy that failed', async () => {
  const { flow, seen } = fake([MADE])
  await flow.make()
  await flow.copy('link')
  assert.equal(flow.view.copied, 'link')
  mock.timers.tick(1999)
  assert.equal(flow.view.copied, 'link')
  mock.timers.tick(1)
  assert.equal(flow.view.copied, null)
  await flow.copy('token')
  assert.deepEqual(seen.copied, [LINK, TOKEN])
  mock.timers.tick(2000)
  seen.refuseCopy = true
  await flow.copy('link')
  assert.equal(flow.view.copied, null)
})

/* ── NO LEAK ───────────────────────────────────────────────────────────── */

test('NO LEAK: a whole mint, copy, hide and run-out writes neither credential anywhere', async () => {
  const storage = new FakeStorage()
  const globals = globalThis as { localStorage?: unknown; sessionStorage?: unknown }
  const before = [globals.localStorage, globals.sessionStorage]
  globals.localStorage = storage
  globals.sessionStorage = storage
  try {
    const s = await signedIn({ canAdd: true })
    let clipboard = ''
    const flow = flowOf({ copy: async (t) => void (clipboard = t) })
    await flow.make()
    assert.equal(flow.view.phase.kind, 'made')
    await flow.copy('link')
    assert.equal(clipboard, LINK)
    await checkForNewDevices({ held: async () => ({ userId: uuid(1), deviceId: uuid(10) }), read: async () => accountState.devices })
    flow.hide()
    assert.ok(written.some((w) => w.startsWith('storage ')), 'the spy does see storage writes')
    const all = [...written, ...s.calls, ...s.bodies, JSON.stringify(accountState)].join('\n')
    assert.ok(!all.includes(TOKEN))
  } finally {
    ;[globals.localStorage, globals.sessionStorage] = before
  }
})

/* ── NOTICE ────────────────────────────────────────────────────────────── */

const dev = (n: number, name: string, extra: Partial<Device> = {}): Device => ({ id: uuid(n), name, createdAt: '2029-01-01T00:00:00.000Z' as Device['createdAt'], ...extra }) as Device
const laptop = dev(10, 'Work laptop')
const pixel = dev(11, 'Pixel 9', { addedBy: laptop.id })

const names = () => deviceNotice.pending.map((d) => d.name)

function noticeOver(storage: FakeStorage, list: () => Device[], self = 10) {
  return () => checkForNewDevices({ held: async () => ({ userId: uuid(1), deviceId: uuid(self) }), read: async () => list(), storage: () => storage })
}

test('NOTICE: nothing on the first run; then each new device until it is seen, and never again', async () => {
  const storage = new FakeStorage()
  let list = [laptop, dev(12, 'Fold')]
  const check = noticeOver(storage, () => list)
  await check()
  assert.deepEqual(deviceNotice.pending, [])

  list = [...list, pixel]
  await check()
  assert.deepEqual(names(), ['Pixel 9'])
  assert.equal(noticeText(deviceNotice.pending, deviceNotice.devices), '“Pixel 9” was added to your account from Work laptop.')
  clearDeviceNotice() // a reload
  await check()
  assert.equal(deviceNotice.pending.length, 1, 'not dismissed, so still owed')

  acknowledgeDevices(uuid(1), [pixel.id], () => storage)
  assert.deepEqual(deviceNotice.pending, [])
  await check()
  assert.deepEqual(deviceNotice.pending, [])
})

test('NOTICE: this browser and a revoked device are not news; several at once are counted', async () => {
  const storage = new FakeStorage()
  let list = [laptop]
  await noticeOver(storage, () => list)()
  list = [laptop, dev(13, 'Gone', { revokedAt: '2029-02-01T00:00:00.000Z' as Device['createdAt'] })]
  await noticeOver(storage, () => list)()
  assert.deepEqual(deviceNotice.pending, [])
  list = [laptop, pixel, dev(14, 'Tablet'), dev(15, 'Me, re-enrolled')]
  await noticeOver(storage, () => list, 15)()
  assert.equal(noticeText(deviceNotice.pending, deviceNotice.devices), '2 devices were added to your account.')
  assert.equal(noticeText([dev(14, 'Tablet')], list), '“Tablet” was added to your account.')
})

test('NOTICE: a browser that keeps no storage says nothing rather than guessing', async () => {
  const broken = () => { throw new DOMException('denied', 'SecurityError') }
  await assert.rejects(checkForNewDevices({ held: async () => ({ userId: uuid(1), deviceId: uuid(10) }), read: async () => [laptop, pixel], storage: broken }))
  assert.deepEqual(deviceNotice.pending, [])
})

test('NOTICE: checked each time a session becomes ready, not on every status', () => {
  let checks = 0
  const feed = createReadyEdge(() => void checks++)
  for (const ready of [false, true, true, false, true]) feed({ ready })
  assert.equal(checks, 2)
})

/* ── ADDED FROM, and what is on screen ─────────────────────────────────── */

test('ADDED FROM: named when the server says and the list holds it, absent otherwise', () => {
  assert.equal(addedFromLine(pixel, [laptop, pixel]), 'ADDED FROM WORK LAPTOP')
  assert.equal(addedFromLine(laptop, [laptop, pixel]), undefined)
  assert.equal(addedFromLine(pixel, [pixel]), undefined)
})

const html = async (component: object, props: object = {}) => (await renderToString(createSSRApp({ render: () => h(component, props) }))).replace(/<!--.*?-->/g, '')

test('the box, state by state, to the frames’ words', async () => {
  const { flow } = fake([{ kind: 'failed', status: 503 }, { kind: 'limited', retryAfterSec: 440 }, MADE])
  const render = () => html(AddDevice, { flow })
  let page = await render()
  assert.match(page, /Makes a link that signs one new device in to your account\. It works once, and only for a short time\./)
  assert.match(page, /MAKE A LINK/)

  await flow.make()
  page = await render()
  for (const text of ['Couldn’t make a link.', 'The server didn’t answer. If you made a link earlier, it may have stopped working.', 'ACCOUNT · 503', 'RETRY']) assert.ok(page.includes(text), text)

  await flow.make()
  page = await render()
  assert.ok(page.includes('That’s a lot of links.') && page.includes('7:20') && page.includes('The last one you made still works'))
  assert.match(page, /<button[^>]*disabled[^>]*>\s*MAKE A LINK/)

  mock.timers.tick(440_000)
  await flow.make()
  page = await render()
  for (const text of ['10:00 LEFT', LINK, 'SERVER catenary.example · TOKEN', 'COPY LINK', 'COPY TOKEN', 'HIDE', 'Opening it in a browser does nothing.', 'so don’t post it in a chat']) assert.ok(page.includes(text), text)
  assert.ok(page.replace(/<wbr[^>]*>/g, '').includes(`>${TOKEN}</span>`), 'the token is shown with no spaces added')

  mock.timers.tick(600_000)
  page = await render()
  assert.ok(page.includes('That link has run out.') && page.includes('MAKE ANOTHER'))
  assert.ok(!page.includes(TOKEN))
})

test('the notice renders with its two actions, and not at all when there is none', async () => {
  assert.ok(!(await html(DeviceNotice)).includes('SEE DEVICES'))
  deviceNotice.devices = [laptop, pixel]
  deviceNotice.pending = [pixel]
  const page = await html(DeviceNotice)
  assert.ok(page.includes('role="status"') && page.includes('SEE DEVICES') && page.includes('DISMISS') && page.includes('from Work laptop.'))
})
