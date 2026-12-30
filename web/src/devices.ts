/* CANT-396 — what a device row says, and what this browser says of itself.
 *
 * PURE OF VUE AND OF THE NETWORK so a test drives every branch with a fixed
 * clock and a user-agent string. Everything here is derived at render time
 * from the fields `GET /devices` serves (invariant 3: nothing is stored that
 * could disagree with them). `UNUSED 30+ DAYS` in particular is computed from
 * `last_seen_at`, never carried as a flag.
 *
 * The absent parts of a self-report (an older build, a device that has not
 * launched since the fields existed) are a dash, never a guess and never the
 * word `undefined` (the schema's own rule for `Device.kind`).
 */

import type { Device, DeviceKind } from '@/wire/generated'
import { fullStamp, railStamp } from '@/lib/format'

export const DASH = '—'

const DAY_MS = 86_400_000

/** Days unseen at or beyond which a row is flagged. */
export const UNUSED_AFTER_DAYS = 30

const KIND_WORD: Record<Exclude<DeviceKind, 'unknown'>, string> = {
  web: 'WEB',
  android: 'ANDROID',
  desktop: 'DESKTOP',
}

/** The kind as a word, or a dash for an absent kind and for an `unknown` one a
 *  newer server added — drawn identically to the Dart client. */
export function kindWord(kind: DeviceKind | undefined): string {
  return kind === undefined || kind === 'unknown' ? DASH : KIND_WORD[kind]
}

/** `LAST SEEN` text for a row that is not this device: a clock today, a weekday
 *  within the week, then a day count. The server writes the time to a five
 *  minute precision, so nothing finer is shown. Absent is a dash. */
export function lastSeenWord(lastSeenAt: string | undefined, now: Date): string {
  if (lastSeenAt === undefined) return DASH
  const days = Math.floor((now.getTime() - new Date(lastSeenAt).getTime()) / DAY_MS)
  if (days < 7) return railStamp(lastSeenAt, now)
  return `${days} DAYS`
}

/** Seen last at least `UNUSED_AFTER_DAYS` ago. A device never seen is not
 *  flagged: absence says nothing about how long it has been idle. */
export function isUnused(d: Device, now: Date): boolean {
  if (d.lastSeenAt === undefined) return false
  return now.getTime() - new Date(d.lastSeenAt).getTime() >= UNUSED_AFTER_DAYS * DAY_MS
}

/** The mono line under a device's name: `KIND · CLIENT · LAST SEEN …`, the
 *  current device saying `ACTIVE NOW` because it is making the request. */
export function metaLine(d: Device, opts: { now: Date; isThis: boolean }): string {
  const seen =
    d.revokedAt !== undefined
      ? `REVOKED ${fullStamp(d.revokedAt)}`
      : opts.isThis
        ? 'ACTIVE NOW'
        : `LAST SEEN ${lastSeenWord(d.lastSeenAt, opts.now)}`
  const client = d.client !== undefined && d.client.trim() !== '' ? d.client : DASH
  return [kindWord(d.kind), client, seen].join(' · ')
}

/** `ADDED FROM WORK LAPTOP` (ACC-12), from the name of the device `added_by`
 *  points at. Absent, never UNKNOWN, when the server does not say or the list
 *  does not hold that device (canvas note 46). */
export function addedFromLine(d: Device, devices: readonly Device[]): string | undefined {
  const by = devices.find((o) => o.id === d.addedBy)
  return by === undefined ? undefined : `ADDED FROM ${by.name.toUpperCase()}`
}

/**
 * What the sign-in field holds, as a token: an invitation link
 * `https://<host>/#enroll=<token>` gives its token, anything else is itself.
 * The same shape `parseEnrollLink` (app/lib/store/enrollment.dart) accepts.
 * The link's origin is ignored: this client only ever enrolls with the server
 * that served it.
 */
export function enrollTokenFrom(pasted: string): string {
  const text = pasted.trim()
  let url: URL
  try {
    url = new URL(text)
  } catch {
    return text
  }
  const link =
    (url.protocol === 'http:' || url.protocol === 'https:') &&
    url.username === '' &&
    url.password === '' &&
    !text.split('#')[0].includes('?') &&
    url.pathname === '/'
  return (link ? /^#enroll=([A-Za-z0-9_-]{43})$/.exec(url.hash)?.[1] : undefined) ?? text
}

const BROWSERS: ReadonlyArray<[RegExp, string]> = [
  // Order matters: Edge and Opera carry `Chrome/`, Chrome carries `Safari/`.
  [/Edg(?:e|A|iOS)?\//, 'EDGE'],
  [/OPR\/|Opera/, 'OPERA'],
  [/Firefox\/|FxiOS\//, 'FIREFOX'],
  [/Chrome\/|CriOS\//, 'CHROME'],
  [/Safari\//, 'SAFARI'],
]

const SYSTEMS: ReadonlyArray<[RegExp, string]> = [
  // Android's UA also says Linux, and iOS's says Mac OS X.
  [/Android/, 'ANDROID'],
  [/iPhone|iPad|iPod/, 'IOS'],
  [/Windows/, 'WINDOWS'],
  [/CrOS/, 'CHROMEOS'],
  [/Mac OS X|Macintosh/, 'MACOS'],
  [/Linux|X11/, 'LINUX'],
]

/**
 * The short label this browser reports for itself on launch, as `FIREFOX ·
 * LINUX` — the schema's own example. Read from the user-agent string, the only
 * thing a page has, and a label for the person's own list: display-only,
 * nothing authorizes on it. A part the string does not name is left out rather
 * than invented; a string that names neither yields undefined and the report
 * sends no `client` at all.
 */
export function describeBrowser(userAgent: string): string | undefined {
  const browser = BROWSERS.find(([re]) => re.test(userAgent))?.[1]
  const system = SYSTEMS.find(([re]) => re.test(userAgent))?.[1]
  const parts = [browser, system].filter((p): p is string => p !== undefined)
  return parts.length ? parts.join(' · ') : undefined
}
