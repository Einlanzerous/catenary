/* CANT-430 — "a device was added to your account" (ACC-13, M-ACC-11).
 *
 * No push and no new frame: at launch, on reconnect and on foreground the
 * device list is read and compared with the ids this browser has already been
 * shown, held in `localStorage` per account. IDS ONLY are ever stored.
 *
 * A device stays in the notice until it is dismissed or the devices view is
 * opened (canvas note 47), across reloads. The first run has nothing to compare
 * with, so it records what it finds and says nothing. A browser that will not
 * keep `localStorage` never shows a notice: the check rejects each time, and
 * `main.ts` logs it.
 */

import { reactive } from 'vue'
import type { Device } from '@/wire/generated'

export const deviceNotice = reactive({
  /** Added since this browser last looked, oldest first. */
  pending: [] as Device[],
  /** The list `pending` came from, for the adding device's name. */
  devices: [] as Device[],
})

type SeenStorage = Pick<Storage, 'getItem' | 'setItem'>

export interface NoticeSeams {
  /** The held credential: whose list this is, and which row is this browser. */
  held: () => Promise<{ userId: string; deviceId: string } | null>
  read: () => Promise<Device[]>
  storage?: () => SeenStorage
}

const browserStorage = (): SeenStorage => localStorage
const key = (userId: string) => `catenary.devices-seen.${userId}`

function seenIds(storage: SeenStorage, userId: string): Set<string> | null {
  const raw = storage.getItem(key(userId))
  if (raw === null) return null
  try {
    const ids: unknown = JSON.parse(raw)
    return Array.isArray(ids) ? new Set(ids.map(String)) : null
  } catch {
    return null
  }
}

const save = (storage: SeenStorage, userId: string, ids: Set<string>) => storage.setItem(key(userId), JSON.stringify([...ids]))

// Bumped by every check and clear, so an older read cannot overwrite a newer.
let run = 0

export async function checkForNewDevices(seams: NoticeSeams): Promise<void> {
  const n = ++run
  const held = await seams.held()
  if (!held) return
  const devices = await seams.read()
  if (n !== run) return
  const storage = (seams.storage ?? browserStorage)()
  const before = seenIds(storage, held.userId)
  const seen = before ?? new Set(devices.map((d) => d.id))
  seen.add(held.deviceId)
  // A device that is already revoked is not news.
  for (const d of devices) if (d.revokedAt !== undefined) seen.add(d.id)
  save(storage, held.userId, seen)
  deviceNotice.devices = devices
  deviceNotice.pending = devices.filter((d) => !seen.has(d.id))
}

/** The person has been shown these: DISMISS, or the devices view. */
export function acknowledgeDevices(userId: string, ids: readonly string[], storage: () => SeenStorage = browserStorage): void {
  deviceNotice.pending = deviceNotice.pending.filter((d) => !ids.includes(d.id))
  if (userId === '') return
  try {
    const s = storage()
    const seen = seenIds(s, userId)
    if (seen) save(s, userId, new Set([...seen, ...ids]))
  } catch {
    // Storage that will not be written says nothing next time either.
  }
}

export function clearDeviceNotice(): void {
  run++
  deviceNotice.pending = []
  deviceNotice.devices = []
}

export function noticeText(pending: readonly Device[], devices: readonly Device[]): string {
  if (pending.length > 1) return `${pending.length} devices were added to your account.`
  const [d] = pending
  if (d === undefined) return ''
  const by = devices.find((o) => o.id === d.addedBy)
  return `“${d.name}” was added to your account${by ? ` from ${by.name}` : ''}.`
}

/** Reconnect and launch are both a session becoming ready; feed every status. */
export function createReadyEdge(check: () => void) {
  let ready = false
  return (status: { ready: boolean }) => {
    if (status.ready && !ready) check()
    ready = status.ready
  }
}
