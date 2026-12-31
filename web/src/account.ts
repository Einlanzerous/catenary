/* CANT-38 — the account surface: enrollment, device naming and the session
 * list, as conventional forms over CANT-28/29/30/117's REST endpoints.
 *
 * STORES THE CREDENTIAL AND SHOWS THE FORMS. It reuses CANT-152's credential
 * layer (`@/transport`) — `enrollDevice`, `IdbCredentialStore`,
 * `enrollCredential`/`reenrollCredential`, `store.read()` — rather than a
 * second store, and it does NOT start the live transport itself: that is
 * `store.ts`'s `startSession` (CANT-39). The seam between the two is
 * `onEnrolled` — a login or a re-enrollment that has written a new pair to
 * the store says so, and whoever composed the app (main.ts) restarts the
 * session over it. This module never imports the transport wiring, so the
 * forms stay testable over a scripted fetch with no socket in sight.
 *
 * `createRefreshingCredential` IS used here, for the authenticated reads
 * below (`GET /devices`, `POST /devices/{id}/revoke`) — that is CANT-31 §1–§3's
 * safe, single-flight refresh, not the socket. Rolling a refresh by hand here
 * would risk exactly the replay CANT-29 exists to punish: a lost `/refresh`
 * response leaves the stored refresh token spent, and a naive retry becomes a
 * replay once the reuse grace window passes. Every authenticated call below
 * mirrors `transport.ts`'s own `syncOnce`/`fetchPage` shape for that reason —
 * one call, Catenary's own 401 read from the BODY and not just the status,
 * one retry through `onSyncUnauthorized`, `answered()` on a genuine answer.
 */

import { reactive } from 'vue'
import {
  browserLock,
  createRefreshingCredential,
  EnrollAnswerUnreadable,
  enrollCredential,
  enrollDevice,
  EnrollRefused,
  IdbCredentialStore,
  isCatenaryUnauthorized,
  MemoryCredentialStore,
  NOT_TERMINAL,
  reenrollCredential,
  type Credential,
  type CredentialHost,
  type CredentialSeam,
  type CredentialStore,
  type Lock,
  type Terminal,
} from '@/transport'
import { clearDeviceNotice } from '@/device-notice'
import { enrollTokenFrom } from '@/devices'
import {
  decodeDeviceEnrollmentResponse,
  decodeDeviceListResponse,
  decodeDeviceRevokeOthersResponse,
  decodeServerError,
  encodeDevicePatchRequest,
  type Device,
  type DeviceListResponse,
  type DevicePatchRequest,
} from '@/wire/generated'

export type AccountMode = 'login' | 'sessions'

interface AccountState {
  /** 'login' until a credential is found or minted; 'sessions' once one is
   *  held. The honest SSR default — nothing durable has been read yet, same
   *  reasoning as ConnectionBanner's "no number before a page has landed". */
  mode: AccountMode
  busy: boolean
  error: string | null
  /** Set when a credential was stored and the session over it would not start
   *  (`restartAfterEnrollment`). Its own field: `error` is cleared and rewritten
   *  by the device list's loads, which would swallow it (CANT-240). */
  sessionError: string | null
  /** The caller's own devices, oldest first, revoked ones included — exactly
   *  as `GET /devices` serves them (CANT-117). */
  devices: Device[]
  /** The last `GET /devices` said `can_add_device: true` (CANT-430). False until
   *  a read has; the add control is offered on this and nothing else. */
  canAddDevice: boolean
  /** What a person-initiated change (rename, revoke, sign out everywhere else)
   *  said when it failed, shown over the list. Its own field: `error` is the
   *  LOAD's, rewritten by every read, and a failed change must not be swallowed
   *  by a re-read. Cleared when the next change starts. */
  actionError: string | null
  /** `ACCOUNT · 503` for a load the server answered with a status, null for one
   *  that never got an answer. Display-only (ACC-05). */
  errorCode: string | null
  /** This browser's own device id — `EnrollResponse.device_id` /
   *  `StoredCredential.deviceId` — set whenever a credential is minted or
   *  read. Lets the session list mark which row is THIS device: CANT-117
   *  allows revoking it, and doing so ends the tab making the request, which
   *  is worth a person seeing before they click rather than discovering it. */
  deviceId: string | null
  /** Set only by the credential layer's own terminal callback: a refresh
   *  Catenary itself refused (CANT-31 §5). ConnectionBanner names this "CANT-38
   *  designs the real experience, re-enrollment included" — the sessions view
   *  below is that experience. */
  terminal: Terminal
}

export const accountState: AccountState = reactive({
  mode: 'login',
  busy: false,
  error: null,
  sessionError: null,
  devices: [],
  canAddDevice: false,
  actionError: null,
  errorCode: null,
  deviceId: null,
  terminal: NOT_TERMINAL,
})

export interface AccountSeams {
  /** The server's origin; every route below is appended to it. Default ''
   *  (same origin) — the Go binary serves the API and this static app
   *  together, so a relative path is the right one in production. */
  baseUrl?: string
  fetch?: typeof globalThis.fetch
  store?: CredentialStore
  lock?: Lock
}

let seams: AccountSeams & { baseUrl: string } = { baseUrl: '' }
let storePromise: Promise<CredentialStore> | null = null
let cred: CredentialSeam | null = null

const host: CredentialHost = {
  terminal(t) {
    accountState.terminal = t
  },
  notify() {},
  // The account view has its own RETRY; the live session's `/sync` is what
  // recovers from the edge's sign-in wall (CANT-400).
  edgeAuthRequired() {},
}

/**
 * Rebuilds the account layer over new seams — `smoke.ts` passes a
 * `MemoryCredentialStore` and a scripted fetch, exactly as `useOutbox` does
 * for CANT-36's store. Resets every reactive field: a reconfigure is a new
 * browser context, not a continuation of the old one.
 */
export function configureAccount(next: AccountSeams = {}): void {
  seams = { baseUrl: '', ...next }
  storePromise = null
  cred = null
  accountState.mode = 'login'
  accountState.busy = false
  accountState.error = null
  accountState.devices = []
  accountState.canAddDevice = false
  accountState.actionError = null
  accountState.errorCode = null
  accountState.deviceId = null
  accountState.terminal = NOT_TERMINAL
}

function openStore(): Promise<CredentialStore> {
  if (seams.store) return Promise.resolve(seams.store)
  if (!storePromise) {
    // A STORE THAT WOULD NOT OPEN IS NOT REMEMBERED. `login()` tells a person
    // whose storage is blocked to allow it and try again, and a rejection
    // cached here would answer that second try without ever asking the
    // browser again.
    const opening: Promise<CredentialStore> =
      typeof indexedDB === 'undefined' ? Promise.resolve(new MemoryCredentialStore()) : IdbCredentialStore.open()
    storePromise = opening
    opening.catch(() => {
      if (storePromise === opening) storePromise = null
    })
  }
  return storePromise
}

/**
 * The store, opened and read once — `login()`'s question before it spends a
 * token. Two things here are not "it opened, so it will do":
 *
 * NOWHERE DURABLE IS A REFUSAL. `openStore()`'s in-memory fallback is for a
 * host with no `indexedDB` at all, and a login over it would look signed in
 * while holding a pair the next reload forgets, with the token gone.
 *
 * A HANDLE THAT DIED IS NOT THE BROWSER SAYING NO. The database closes itself
 * under a tab when another tab upgrades it (db.ts's `onversionchange`), and
 * the store (CANT-408's `CatenaryConnection`) now reopens its own handle. A
 * failed read still drops the cache and asks once more over a fresh open before
 * calling it unavailable, which is also what a newer schema (`ReloadNeeded`)
 * ends in.
 */
async function readableStore(): Promise<CredentialStore> {
  if (seams.store) {
    await seams.store.read()
    return seams.store
  }
  if (typeof indexedDB === 'undefined') throw new Error('account: no IndexedDB in this context')
  try {
    const store = await openStore()
    await store.read()
    return store
  } catch {
    storePromise = null
    const store = await openStore()
    await store.read()
    return store
  }
}

/** The credential store these forms write — the one `startSession` must
 *  read, so a login and the session it starts agree on which pair is held. */
export const credentialStore = (): Promise<CredentialStore> => openStore()

const enrolledFns = new Set<() => void>()

/**
 * Called after every login or re-enrollment that has written a new pair to
 * the store — the moment the app must start (or restart) its transport over
 * it. Returns the unsubscribe. A listener that throws does not stop the
 * others, and never turns a successful login into a failed one.
 */
export function onEnrolled(fn: () => void): () => void {
  enrolledFns.add(fn)
  return () => enrolledFns.delete(fn)
}

async function credential(): Promise<CredentialSeam> {
  if (cred) return cred
  const store = await openStore()
  const built = createRefreshingCredential({
    baseUrl: seams.baseUrl,
    store,
    ...(seams.fetch ? { fetch: seams.fetch } : {}),
    ...(seams.lock ? { lock: seams.lock } : {}),
  })
  built.attach(host)
  cred = built
  return built
}

function httpFetch(path: string, init?: RequestInit): Promise<Response> {
  return (seams.fetch ?? globalThis.fetch)(path, init)
}

/** Set by `beginReenroll()` and consumed by the very next
 *  `checkExistingCredential()` — the one AccountView's `onMounted` runs. A
 *  held (possibly dead) credential is exactly what a re-enroll is replacing,
 *  so THIS one mount must not auto-navigate past the form it was opened to
 *  show. Module-level rather than on `accountState` itself: it is intent for
 *  the next mount, not something a render should ever read. */
let pendingReenroll = false

/**
 * Checked once on mount (AccountView's `onMounted` — never during SSR, since
 * IndexedDB does not exist there): a credential already on this device skips
 * straight to the session list rather than asking to log in again — UNLESS
 * this mount was opened by `requestReenrollBeforeMount()` (ConnectionBanner's
 * RE-ENROLL, clicked before the account view exists at all), in which case
 * staying on the login form is the entire point of the click.
 */
export async function checkExistingCredential(): Promise<void> {
  if (pendingReenroll) {
    pendingReenroll = false
    return
  }
  const store = await openStore()
  const held = await store.read()
  accountState.mode = held ? 'sessions' : 'login'
  accountState.deviceId = held?.deviceId ?? null
  if (held) await loadDevices()
}

/**
 * The credential store would not open, or would not be read, BEFORE the token
 * was sent. Nothing has been spent, which is the whole reason `login()` asks
 * first: a browser that blocks storage blocks it on every try, and without
 * this each try would burn one single-use token to learn the same thing.
 */
class StorageUnavailable extends Error {
  constructor(cause: unknown) {
    super('account: the credential store could not be opened or read', { cause })
    this.name = 'StorageUnavailable'
  }
}

/**
 * `POST /enroll` answered 200 with a pair, and this device then failed to keep
 * it (CANT-228, the web's half of CANT-220 ruling 8). The token is spent by
 * then, so the unreachable text's "try again" would be refused.
 */
class CredentialNotStored extends Error {
  constructor(cause: unknown) {
    super('account: the server issued a credential and this device could not store it', { cause })
    this.name = 'CredentialNotStored'
  }
}

/** The app's `_notStored` (app/lib/store/enrollment.dart), word for word — one
 *  event, one sentence, on both clients. `account.test.ts` reads the Dart
 *  source and fails when either moves alone. */
export const CREDENTIAL_NOT_STORED_TEXT =
  'The server accepted that token, but this device could not save the credential. The token is now used — ask whoever invited you for a fresh one.'

/**
 * TOLD APART BY TYPE, never by matching a message. What is left once the typed
 * cases are gone is a failure before any status arrived — the request itself —
 * and that alone is "could not reach the server". Of the statuses, only 400
 * and 401 are Catenary refusing (internal/api/router.go); any other — its own
 * 500, or a 502, 404 or 429 from a hop in front of it — is the server failing
 * to answer, and it does not get to tell a person to throw away a token nobody
 * refused.
 */
function enrollErrorText(e: unknown): string {
  if (e instanceof CredentialNotStored) return CREDENTIAL_NOT_STORED_TEXT
  if (e instanceof StorageUnavailable) {
    return 'This browser would not let Catenary store a credential, so the token was not sent and is still unused. Allow storage for this site — a private window may block it — and try again.'
  }
  // A 200 THAT COULD NOT BE READ. Not the storage text — nothing reached the
  // store — and not a promise that the token is spent either: Catenary's own
  // 200 has spent it, but a 200 from something in front of Catenary (a captive
  // portal's page) has not, and from here the two look the same. So it says
  // what is known and what to do in both cases (invariant 3).
  if (e instanceof EnrollAnswerUnreadable) {
    return 'The server answered, but not with anything this app could read. The token may already be used — if trying again is refused, ask whoever invited you for a fresh one.'
  }
  if (!(e instanceof EnrollRefused)) return 'Could not reach the server — check your connection and try again.'
  if (e.status === 400) return 'That does not look like a valid enrollment token or device name.'
  if (e.status !== 401) return 'The server could not answer just now — the token was not refused. Try again in a moment.'
  // CANT-28's ONE REFUSAL SHAPE: unknown, expired, already-redeemed and
  // deactivated-account tokens all answer identically, on purpose — so this
  // is the one message for all of them too.
  return 'That enrollment token was not accepted — it may be wrong, expired or already used. Ask whoever invited you for a fresh one.'
}

/**
 * `POST /enroll`, the login form's submit. First enrollment on a fresh
 * device (`enrollCredential`) unless this device already holds a credential
 * — including one Catenary stopped recognizing, CANT-31 §6's credential
 * terminal — in which case the SAME form re-enrolls it (`reenrollCredential`).
 */
export async function login(enrollmentToken: string, deviceName: string): Promise<boolean> {
  accountState.busy = true
  accountState.error = null
  try {
    // ASKED BEFORE THE TOKEN IS SPENT (`readableStore`), so that storage this
    // browser will not give — the common way to fail — costs nothing. It
    // proves the store opens and reads, not that the write below will land (a
    // full quota still fails there), and what it reads is discarded: which of
    // enroll and re-enroll applies is decided on the read after the answer, as
    // it always was.
    let store: CredentialStore
    try {
      store = await readableStore()
    } catch (e) {
      throw new StorageUnavailable(e)
    }
    const stored = await enrollDevice(
      { baseUrl: seams.baseUrl, ...(seams.fetch ? { fetch: seams.fetch } : {}) },
      // A pasted invitation link is a token with an address around it.
      enrollTokenFrom(enrollmentToken),
      deviceName,
    )
    // Past this line the token is spent, and a failure is this device's. It is
    // NOT swallowed to let the screen proceed: a session that looks logged in
    // and holds no durable credential is a worse lie than the error text.
    try {
      const lock = seams.lock ?? browserLock()
      const held = await store.read()
      if (held) await reenrollCredential(store, lock, stored)
      else await enrollCredential(store, lock, stored)
    } catch (e) {
      throw new CredentialNotStored(e)
    }
    // The store just changed under whatever seam was built before; a stale
    // one would answer from the OLD pair's cache. Rebuilt lazily, next use.
    cred = null
    accountState.terminal = NOT_TERMINAL
    accountState.mode = 'sessions'
    accountState.deviceId = stored.deviceId
    accountState.canAddDevice = false // the next read says for this account
    for (const fn of [...enrolledFns]) {
      try {
        fn()
      } catch (e) {
        console.error('catenary account: an onEnrolled listener threw', e)
      }
    }
    await loadDevices()
    return true
  } catch (e) {
    // The text is all a person sees; the cause is for whoever is asked why.
    if (e instanceof Error && e.cause !== undefined) console.error(`catenary account: ${e.message}`, e.cause)
    accountState.error = enrollErrorText(e)
    return false
  } finally {
    accountState.busy = false
  }
}

/** A `GET /devices` that got a status which is not 200 — the status is what
 *  ACC-05 prints, so it travels with the error. */
class DevicesHttpError extends Error {
  constructor(readonly status: number) {
    super(`devices: HTTP ${status}`)
    this.name = 'DevicesHttpError'
  }
}

/** One `GET /devices`; null for Catenary's own 401 — mirrors
 *  `transport.ts`'s `syncOnce`, the one place this protocol already reads a
 *  refusal from the body rather than the status alone. */
async function devicesOnce(c: CredentialSeam, presented: Credential): Promise<DeviceListResponse | null> {
  const res = await httpFetch(`${seams.baseUrl}/devices`, {
    headers: { Authorization: `Bearer ${presented.accessToken}` },
  })
  const body = await res.text()
  if (isCatenaryUnauthorized(res.status, body)) {
    c.answered()
    return null
  }
  if (res.status !== 200) throw new DevicesHttpError(res.status)
  c.answered()
  return decodeDeviceListResponse(JSON.parse(body))
}

/** What `authedRequest` answers: the status and the unread body of a genuine
 *  answer from Catenary (anything but its own 401). */
export interface AuthedResponse {
  status: number
  body: string
  /** The server's `Date` header, for a caller that measures from its clock. */
  date: string | null
  /** Mark the answer genuine (CANT-127's hold). The CALLER does it, once it
   *  has decoded a body that is Catenary's: a proxy's 502 or a captive
   *  portal's 200 is not an answer from Catenary, exactly as `devicesOnce`
   *  and `syncOnce` treat them. */
  answered(): void
}

/** A Catenary 401 the credential layer could not repair. */
export class AuthedUnauthorized extends Error {
  constructor(path: string) {
    super(`${path}: 401 unauthorized`)
    this.name = 'AuthedUnauthorized'
  }
}

/**
 * One authenticated request through the credential layer (CANT-270): the same
 * shape `devicesOnce` has — refresh when due, one call, Catenary's own 401 read
 * from the BODY, one retry through `onSyncUnauthorized`, `answered()` on every
 * genuine answer — for callers that need more than `GET /devices`. A status
 * other than 401 is the caller's to read; a request that never got a status
 * rejects, and a 401 the refresh could not repair throws.
 */
export async function authedRequest(path: string, init: { method?: string; json?: unknown; timeoutMs?: number } = {}): Promise<AuthedResponse> {
  const c = await credential()
  await c.refreshIfDue()
  const once = async (presented: Credential): Promise<AuthedResponse | null> => {
    const res = await httpFetch(`${seams.baseUrl}${path}`, {
      method: init.method ?? 'GET',
      headers: {
        Authorization: `Bearer ${presented.accessToken}`,
        ...(init.json !== undefined ? { 'Content-Type': 'application/json' } : {}),
      },
      ...(init.json !== undefined ? { body: JSON.stringify(init.json) } : {}),
      // A request that never answers rejects instead of holding its caller
      // forever (CANT-364): a fresh deadline per attempt, covering the body.
      ...(init.timeoutMs ? { signal: AbortSignal.timeout(init.timeoutMs) } : {}),
    })
    const body = await res.text()
    if (isCatenaryUnauthorized(res.status, body)) {
      c.answered()
      return null
    }
    return { status: res.status, body, date: res.headers.get('Date'), answered: () => c.answered() }
  }
  const presented = await c.current()
  let out = await once(presented)
  if (out === null) {
    out = (await c.onSyncUnauthorized(presented)) ? await once(await c.current()) : null
    if (out === null) throw new AuthedUnauthorized(path)
  }
  return out
}

/** What the list says when it could not be read (ACC-05). A read changes
 *  nothing, so "nothing was changed" is true of every cause. Two causes, two
 *  sentences: no answer at all, and an answer that was not the list. */
export const LOAD_FAILED_TEXT = 'The server did not answer. Nothing was changed.'
export const LOAD_REFUSED_TEXT = 'The server answered with an error. Nothing was changed.'

/** One authenticated `GET /devices`, with the refresh-and-retry. */
async function fetchDevices(): Promise<DeviceListResponse> {
  const c = await credential()
  await c.refreshIfDue()
  const presented = await c.current()
  let list = await devicesOnce(c, presented)
  if (list === null) {
    list = (await c.onSyncUnauthorized(presented)) ? await devicesOnce(c, await c.current()) : null
    if (list === null) throw new Error('devices: 401 unauthorized')
  }
  return list
}

// Reads are numbered as they start; one that finishes after a later one has
// been shown is older than the screen, and is dropped. Judged against what was
// SHOWN, not what was started: a later read that fails must not discard this one.
let reads = 0
let shown = 0

function showDevices(n: number, list: DeviceListResponse): void {
  shown = n
  accountState.devices = list.devices
  accountState.canAddDevice = list.canAddDevice === true
}

/** `GET /devices` — the caller's own devices, as the generated wire type. */
export async function loadDevices(): Promise<void> {
  const n = ++reads
  accountState.busy = true
  accountState.error = null
  accountState.errorCode = null
  try {
    const list = await fetchDevices()
    if (n > shown) showDevices(n, list)
  } catch (e) {
    if (n < shown) return
    accountState.error = e instanceof DevicesHttpError ? LOAD_REFUSED_TEXT : LOAD_FAILED_TEXT
    accountState.errorCode = e instanceof DevicesHttpError ? `ACCOUNT · ${e.status}` : null
  } finally {
    accountState.busy = false
  }
}

/** The same read with nobody waiting on it (the new-device notice's check): it
 *  refreshes a list that is on screen and reports nothing when it fails, by
 *  rejecting for its caller to log. */
export async function readDevices(): Promise<Device[]> {
  const n = ++reads
  const list = await fetchDevices()
  if (n > shown && accountState.mode === 'sessions') {
    accountState.error = null
    accountState.errorCode = null
    showDevices(n, list)
  }
  return list.devices
}

/**
 * What `POST /devices/enrollment` came to (CANT-430). `token` and `link` are two
 * credentials for this account: they are handed to the caller and kept nowhere
 * here, and nothing here logs, so no failure below carries a body or a decode
 * error (the decoder's error quotes a malformed token).
 */
export type MintAnswer =
  | { kind: 'made'; token: string; link: string; lifeMs: number }
  | { kind: 'not-offered' }
  | { kind: 'limited'; retryAfterSec: number }
  /** `status` is null when no usable answer came back. */
  | { kind: 'failed'; status: number | null }

/** One mint, for a person's press: a success replaces any unused token, so it is
 *  never sent to find out whether the route exists (`canAddDevice` says that). */
export async function mintDeviceToken(): Promise<MintAnswer> {
  let res: AuthedResponse
  try {
    res = await authedRequest('/devices/enrollment', { method: 'POST', timeoutMs: 15_000 })
  } catch (e) {
    return { kind: 'failed', status: e instanceof AuthedUnauthorized ? 401 : null }
  }
  // Switched off since the list was read (405), or a hop with no such path.
  if (res.status === 404 || res.status === 405) {
    accountState.canAddDevice = false
    shown = reads // a read still in flight from before cannot bring it back
    void loadDevices()
    return { kind: 'not-offered' }
  }
  try {
    if (res.status === 200) {
      const made = decodeDeviceEnrollmentResponse(JSON.parse(res.body))
      res.answered()
      // Time left is the server's expiry read on the server's clock, so a
      // browser whose clock is wrong counts down the same ten minutes. `Date`
      // is cut to the second, so its end is taken: never more time than there is.
      const serverNow = (res.date ? Date.parse(res.date) + 1000 : NaN) || Date.now()
      return { kind: 'made', token: made.enrollmentToken, link: made.link, lifeMs: Date.parse(made.enrollmentExpiresAt) - serverNow }
    }
    if (res.status === 429) {
      const wait = decodeServerError(JSON.parse(res.body)).retryAfterSec
      if (wait !== undefined) {
        res.answered()
        return { kind: 'limited', retryAfterSec: wait }
      }
    }
  } catch {
    return { kind: 'failed', status: res.status === 200 ? null : res.status }
  }
  return { kind: 'failed', status: res.status }
}

/**
 * ONE CHANGE TO THE ACCOUNT, AND THE RE-READ THAT SHOWS IT (CANT-396). Every
 * mutation below goes through here, so each says its result the same way:
 *
 *   * success is never rendered from the mutation's own answer: `GET /devices`
 *     is read again and that is what the list shows. One 204 stands for
 *     revoked, already-revoked and not-yours alike (CANT-117), and the
 *     revoke-others count is informational by the schema's own words;
 *   * a refusal (any status the caller does not accept) says nothing was
 *     changed, because the server answered and did not do it;
 *   * a request that never got an answer says only that, and that the list
 *     below may be out of date: the server may have acted before the
 *     connection went (invariant 3: nothing claims what this client cannot
 *     know).
 */
/**
 * What a change says when it threw instead of getting a status. A 401 the
 * refresh could not repair IS an answer, and the server did not act on it, so
 * that one says nothing was changed; anything else (no connection, a timeout)
 * is silence, and says only what is not known.
 */
function unansweredText(head: string, e: unknown, unknown_: string): string {
  if (e instanceof AuthedUnauthorized) return `${head}. This device's sign-in was refused, so nothing was changed.`
  return `${head}. The server did not answer, so ${unknown_}.`
}

async function change(
  what: string,
  path: string,
  init: { method: string; json?: unknown },
  accepted: (res: AuthedResponse) => boolean,
): Promise<boolean> {
  accountState.busy = true
  accountState.actionError = null
  try {
    let res: AuthedResponse
    try {
      res = await authedRequest(path, { ...init, timeoutMs: 15_000 })
    } catch (e) {
      accountState.actionError = unansweredText(`Could not ${what}`, e, 'the list below may be out of date')
      return false
    }
    if (!accepted(res)) {
      accountState.actionError = `Could not ${what}. Nothing was changed.`
      return false
    }
    res.answered()
  } finally {
    accountState.busy = false
  }
  await loadDevices()
  return true
}

/**
 * `POST /devices/{id}/revoke`, then a re-read. Revoking the device you are
 * calling from is allowed and not special-cased by the server (CANT-117), and
 * it is the one revoke with no re-read: this tab is now signed out, so the read
 * would be refused and would say the opposite of what just happened. The login
 * form is the honest next screen (the same one RE-ENROLL opens, CANT-31 §6).
 */
export async function revokeDevice(id: string): Promise<boolean> {
  if (id !== accountState.deviceId) {
    return change('revoke that device', `/devices/${id}/revoke`, { method: 'POST' }, (r) => r.status === 204)
  }
  accountState.actionError = null
  let res: AuthedResponse
  try {
    res = await authedRequest(`/devices/${id}/revoke`, { method: 'POST', timeoutMs: 15_000 })
  } catch (e) {
    accountState.actionError = unansweredText('Could not sign this browser out', e, 'it may still be signed in')
    return false
  }
  if (res.status !== 204) {
    accountState.actionError = 'Could not sign this browser out. Nothing was changed.'
    return false
  }
  res.answered()
  clearDeviceNotice()
  beginReenroll()
  return true
}

/** `PATCH /devices/{id}` with a new name, then a re-read. */
export async function renameDevice(id: string, name: string): Promise<boolean> {
  const patch: DevicePatchRequest = { name: name.trim() }
  return change('rename that device', `/devices/${id}`, { method: 'PATCH', json: encodeDevicePatchRequest(patch) }, (r) => r.status === 204)
}

/** `POST /devices/revoke-others`: every live device but this one, as ONE call
 *  the server does atomically. The count it answers is not what the list shows;
 *  the re-read is. A 200 whose body is not a count is not Catenary's answer, so
 *  it is refused rather than trusted. */
export async function revokeOtherDevices(): Promise<boolean> {
  return change('sign out the other devices', '/devices/revoke-others', { method: 'POST' }, (r) => {
    if (r.status !== 200) return false
    try {
      decodeDeviceRevokeOthersResponse(JSON.parse(r.body))
      return true
    } catch {
      return false
    }
  })
}

/**
 * THE DEVICE'S SELF-REPORT, once per launch (CANT-393 / plan ruling 2): `PATCH
 * /devices/{id}` with `kind` and `client`, so a version upgrade changes the
 * row. Like `requestSelfConversation` it takes the session's own seams and
 * touches no `accountState`: nobody asked for it, so a failure has nowhere to
 * be shown, and it rejects for its caller to log. A server that predates the
 * route answers a status and nothing else changes; the row stays a dash.
 */
export async function reportDevice(s: SelfRequestSeams, deviceId: string, report: { kind: 'web'; client?: string }): Promise<boolean> {
  const c = createRefreshingCredential({
    baseUrl: s.baseUrl,
    store: s.store,
    ...(s.fetch ? { fetch: s.fetch } : {}),
    ...(s.lock ? { lock: s.lock } : {}),
  })
  const patch: DevicePatchRequest = { kind: report.kind, ...(report.client ? { client: report.client } : {}) }
  const once = async (presented: Credential): Promise<'ok' | 'unauthorized'> => {
    const res = await (s.fetch ?? globalThis.fetch)(`${s.baseUrl}/devices/${deviceId}`, {
      method: 'PATCH',
      headers: { Authorization: `Bearer ${presented.accessToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify(encodeDevicePatchRequest(patch)),
    })
    const body = await res.text()
    if (res.status === 204) {
      c.answered()
      return 'ok'
    }
    if (isCatenaryUnauthorized(res.status, body)) {
      c.answered()
      return 'unauthorized'
    }
    throw new Error(`device report: HTTP ${res.status}`)
  }
  await c.refreshIfDue()
  const presented = await c.current()
  let outcome = await once(presented)
  if (outcome === 'unauthorized') {
    outcome = (await c.onSyncUnauthorized(presented)) ? await once(await c.current()) : 'unauthorized'
    if (outcome === 'unauthorized') throw new Error('device report: 401 unauthorized')
  }
  return true
}

/** What `requestSelfConversation` needs: the session's own seams, so the call
 *  speaks as the credential the session holds and not as whatever this module
 *  was last configured with. */
export interface SelfRequestSeams {
  baseUrl: string
  store: CredentialStore
  fetch?: typeof globalThis.fetch
  lock?: Lock
}

/**
 * `POST /conversations/self` (CANT-254): find-or-create the caller's
 * conversation with only themselves. No body, idempotent. Resolves true on a
 * 200 and rejects on anything else.
 *
 * UNLIKE EVERY OTHER CALL IN THIS FILE IT TOUCHES NO `accountState` and takes
 * its seams as an argument: it is the ensure-once call (`ensure-self.ts`),
 * made without a person asking, so a failure has nowhere to be shown and must
 * not borrow `error` or `busy` from the views that do ask. The credential is a
 * second instance over the session's own store and lock, which is how this file
 * already holds one beside the transport's.
 */
export async function requestSelfConversation(s: SelfRequestSeams): Promise<boolean> {
  const c = createRefreshingCredential({
    baseUrl: s.baseUrl,
    store: s.store,
    ...(s.fetch ? { fetch: s.fetch } : {}),
    ...(s.lock ? { lock: s.lock } : {}),
  })
  const once = async (presented: Credential): Promise<'ok' | 'unauthorized'> => {
    const res = await (s.fetch ?? globalThis.fetch)(`${s.baseUrl}/conversations/self`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${presented.accessToken}` },
    })
    const body = await res.text()
    if (res.status === 200) {
      c.answered()
      return 'ok'
    }
    if (isCatenaryUnauthorized(res.status, body)) {
      c.answered()
      return 'unauthorized'
    }
    throw new Error(`self conversation: HTTP ${res.status}`)
  }
  const presented = await c.current()
  let outcome = await once(presented)
  if (outcome === 'unauthorized') {
    outcome = (await c.onSyncUnauthorized(presented)) ? await once(await c.current()) : 'unauthorized'
    if (outcome === 'unauthorized') throw new Error('self conversation: 401 unauthorized')
  }
  return true
}

/** Back to the login form after a credential terminal — AccountView's own
 *  RE-ENROLL banner, called on an already-mounted view. Nothing is cleared:
 *  `reenrollCredential` is the only thing that ever replaces a held pair
 *  (CANT-31 §6), and `login()` reaches it because a credential is still held. */
export function beginReenroll(): void {
  accountState.mode = 'login'
  accountState.error = null
}

/**
 * The same, for ConnectionBanner's RE-ENROLL — clicked from OUTSIDE the
 * account view, which is about to mount for the first time. `beginReenroll`
 * alone is not enough here: AccountView's `onMounted` runs
 * `checkExistingCredential()` right after, which would find the held (dead)
 * credential and navigate straight past the very form this click opened —
 * the pr-review finding this closes. `pendingReenroll` is consumed by that
 * one mount, so it never lingers past it.
 */
export function requestReenrollBeforeMount(): void {
  pendingReenroll = true
  beginReenroll()
}
