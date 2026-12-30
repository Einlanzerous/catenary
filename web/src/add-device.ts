/* CANT-430 — "Add a device": what the box under the device list is showing, to
 * the canvas's section 11 (ACC-06, ACC-08 to ACC-11).
 *
 * THIS HOLDS A LIVE CREDENTIAL, so it is one object per mounted box and nothing
 * else: the token and the link live in `view.phase`, are written nowhere, and
 * are dropped when they run out, are hidden, are replaced, or the box goes away
 * (`dispose`). Nothing here logs.
 *
 * Times are deadlines on this browser's clock, measured from the server's own
 * numbers (`lifeMs`, `retryAfterSec`), and re-read on every tick: a laptop that
 * slept is right on waking.
 */

import { reactive } from 'vue'
import { loadDevices, mintDeviceToken, type MintAnswer } from '@/account'

export type AddDevicePhase =
  | { kind: 'idle' }
  | { kind: 'making' }
  /** `host` is the link's, which is what a person types at the new device. */
  | { kind: 'made'; token: string; link: string; host: string; until: number }
  | { kind: 'ran-out' }
  | { kind: 'limited'; until: number }
  | { kind: 'failed'; code: string | null }

export interface AddDeviceDeps {
  mint: () => Promise<MintAnswer>
  /** Re-reads the list when a link runs out: "If your new device is in the list
   *  above, it worked" has to be about a list read since. */
  reread: () => void
  copy: (text: string) => Promise<void>
  now: () => number
}

export const COPIED_MS = 2000

/** `9:41`: whole seconds, rounded up so it never reads 0:00 while it works. */
export function countdown(seconds: number): string {
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`
}

function hostOf(link: string): string {
  try {
    return new URL(link).host
  } catch {
    return ''
  }
}

export function createAddDevice(overrides: Partial<AddDeviceDeps> = {}) {
  const deps: AddDeviceDeps = {
    mint: mintDeviceToken,
    reread: () => void loadDevices(),
    copy: (text) => navigator.clipboard.writeText(text),
    now: () => Date.now(),
    ...overrides,
  }
  const view = reactive({
    phase: { kind: 'idle' } as AddDevicePhase,
    /** Seconds until `made` runs out or `limited` lifts. */
    left: 0,
    copied: null as 'link' | 'token' | null,
  })
  let ticker: ReturnType<typeof setInterval> | undefined
  let copiedTimer: ReturnType<typeof setTimeout> | undefined
  let disposed = false

  function show(phase: AddDevicePhase) {
    clearInterval(ticker)
    clearTimeout(copiedTimer)
    view.copied = null
    view.phase = phase
    if (phase.kind !== 'made' && phase.kind !== 'limited') return
    ticker = setInterval(tick, 500)
    tick()
  }

  function tick() {
    const p = view.phase
    if (p.kind !== 'made' && p.kind !== 'limited') return
    view.left = Math.max(0, Math.ceil((p.until - deps.now()) / 1000))
    if (view.left > 0) return
    if (p.kind === 'limited') return show({ kind: 'idle' })
    show({ kind: 'ran-out' })
    deps.reread()
  }

  async function make() {
    // One at a time: a second mint would replace the first before it was used.
    if (disposed || view.phase.kind === 'making' || view.phase.kind === 'limited') return
    show({ kind: 'making' })
    const answer = await deps.mint()
    if (disposed) return
    switch (answer.kind) {
      case 'made':
        return show({ kind: 'made', token: answer.token, link: answer.link, host: hostOf(answer.link), until: deps.now() + answer.lifeMs })
      case 'limited':
        return show({ kind: 'limited', until: deps.now() + answer.retryAfterSec * 1000 })
      case 'failed':
        return show({ kind: 'failed', code: answer.status === null ? null : `ACCOUNT · ${answer.status}` })
      case 'not-offered':
        return show({ kind: 'idle' })
    }
  }

  async function copy(which: 'link' | 'token') {
    const p = view.phase
    if (p.kind !== 'made') return
    try {
      await deps.copy(which === 'link' ? p.link : p.token)
    } catch {
      return // never COPIED for a copy that did not happen
    }
    if (view.phase !== p) return
    view.copied = which
    clearTimeout(copiedTimer)
    copiedTimer = setTimeout(() => (view.copied = null), COPIED_MS)
  }

  return {
    view,
    make,
    copy,
    tick,
    /** HIDE takes it off the screen and cancels nothing (canvas note 45). */
    hide: () => show({ kind: 'idle' }),
    dispose() {
      disposed = true
      show({ kind: 'idle' })
    },
  }
}

export type AddDeviceFlow = ReturnType<typeof createAddDevice>
