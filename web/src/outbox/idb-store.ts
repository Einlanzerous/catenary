/* The IndexedDB `OutboxStore` — ruling 1, and the only durable one.
 *
 * DATABASE `catenary-outbox`, OWNED BY THE OUTBOX ALONE. It is not a store in
 * CANT-35's `catenary` database: two tickets' stores on one version lineage
 * would need one opener owning every upgrade, and a `deleteDatabase('catenary')`
 * — CANT-24 obligation 4's discard-and-bootstrap — must not be able to reach an
 * unsent message. This file never opens `catenary`, and nothing there opens
 * this. Every future upgrade step of `catenary-outbox` belongs here.
 *
 * THE CONNECTION IS NOT FOR LIFE (CANT-488, as CANT-408 for `catenary`). It
 * is a `CatenaryConnection`: closed under the tab by another tab's upgrade or
 * by the browser, it is reopened at once. A stored schema newer than this
 * tab's code is `ReloadNeeded`, never a write through the old one. A reopen
 * that CREATES the database (site data cleared, or a delete) is refilled from
 * the outbox's memory before anything else touches it, so what the UI shows
 * queued is held somewhere durable; a database merely emptied by another tab's
 * delete is never refilled. An `add` whose transaction's completion was never
 * seen looks the row up by its clientId before it reports failure, so a
 * committed message is not reported lost. BEST EFFORT: if that lookup itself
 * cannot run, the original error is raised.
 *
 * STRICT DURABILITY ON EVERY ENTRY WRITE. Chromium's default is relaxed, where
 * `complete` means visible to other transactions rather than flushed, and a row
 * the UI shows QUEUED has to survive a power cut just after compose. Every
 * operation resolves on its transaction's `complete`, never on a request's
 * `success` — a request can succeed inside a transaction that then aborts.
 */

import type { Uuid } from '@/wire/generated'
import type { OutboxEntry, OutboxStore, StoreFaults } from './types'
import { byOrder } from './memory-store'
import { CatenaryConnection, type UpgradeStep } from '../transport/db'

export const OUTBOX_DB = 'catenary-outbox'
const STORE = 'outbox'
const BY_ACCOUNT_ORDER = 'by_account_order'

const VERSION = 1

/** The outbox database's own upgrade lineage (see above): the version is the
 *  list's length, a step is only ever appended. */
const STEPS: readonly UpgradeStep[] = [
  (db) => {
    const store = db.createObjectStore(STORE, { keyPath: 'clientId' })
    // Unique: two entries of one account can never share an `order`, so a
    // collision is a refused write rather than a silent tie in the drain.
    store.createIndex(BY_ACCOUNT_ORDER, ['accountId', 'order'], { unique: true })
  },
]
if (STEPS.length !== VERSION) throw new Error('outbox db: VERSION and STEPS disagree')

export interface IdbDeps {
  factory: IDBFactory
  keyRange: typeof IDBKeyRange
}

export class IdbOutboxStore implements OutboxStore {
  private snapshot: (() => OutboxEntry[]) | null = null

  private constructor(
    private readonly conn: CatenaryConnection,
    private readonly keyRange: typeof IDBKeyRange,
    private readonly faults: StoreFaults,
  ) {}

  static async open(
    deps: IdbDeps = { factory: indexedDB, keyRange: IDBKeyRange },
    faults: StoreFaults = {},
    name = OUTBOX_DB,
  ): Promise<IdbOutboxStore> {
    let self: IdbOutboxStore | null = null
    const conn = await CatenaryConnection.open({
      factory: deps.factory,
      name,
      steps: STEPS,
      afterReopen: (db, created) => (self && created ? self.refill(db) : Promise.resolve()),
      eager: true,
    })
    self = new IdbOutboxStore(conn, deps.keyRange, faults)
    return self
  }

  rememberWith(snapshot: () => OutboxEntry[]): void {
    this.snapshot = snapshot
  }

  /** A reopen that CREATED the database (it was cleared or deleted under the
   *  tab), under a tab that holds entries: put them back, in one strict
   *  transaction, before the handle is handed out. An empty database that this
   *  open did not create was emptied by another tab's delete, and is left
   *  alone: refilling it would undo that. */
  private refill(db: IDBDatabase): Promise<void> {
    const held = this.snapshot?.() ?? []
    if (held.length === 0) return Promise.resolve()
    return new Promise<void>((resolve, reject) => {
      const tx = db.transaction(STORE, 'readwrite', { durability: 'strict' })
      const store = tx.objectStore(STORE)
      const count = store.count()
      count.onsuccess = () => {
        if (count.result === 0) for (const e of held) store.put(e)
        // (A fresh tab that wrote first makes this a no-op; best effort.)
      }
      tx.oncomplete = () => resolve()
      tx.onabort = () => reject(tx.error ?? new Error('outbox refill aborted'))
    })
  }

  private async write(): Promise<IDBTransaction> {
    const db = await this.conn.db()
    return this.faults.relaxedDurability
      ? db.transaction(STORE, 'readwrite')
      : db.transaction(STORE, 'readwrite', { durability: 'strict' })
  }

  /** Resolves on `complete` — and, under `neverCompletes`, aborts the
   *  transaction after its last request so `complete` never comes. */
  private done<T>(tx: IDBTransaction, value: () => T): Promise<T> {
    return new Promise<T>((resolve, reject) => {
      tx.oncomplete = () => resolve(value())
      // A failed request aborts its transaction, and `tx.error` then names
      // why (a ConstraintError on the order index, say).
      tx.onabort = () => reject(tx.error ?? new Error('outbox transaction aborted'))
    })
  }

  async add(entry: Omit<OutboxEntry, 'order'>): Promise<OutboxEntry> {
    try {
      const tx = await this.write()
      const store = tx.objectStore(STORE)
      let stored: OutboxEntry | undefined
      const range = this.keyRange.bound([entry.accountId, -Infinity], [entry.accountId, Infinity])
      const cursor = store.index(BY_ACCOUNT_ORDER).openCursor(range, 'prev')
      cursor.onsuccess = () => {
        const highest = (cursor.result?.value as OutboxEntry | undefined)?.order ?? 0
        stored = { ...entry, order: highest + 1 } as OutboxEntry
        const put = store.put(stored)
        if (this.faults.neverCompletes) put.onsuccess = () => tx.abort()
      }
      return await this.done(tx, () => stored!)
    } catch (e) {
      // THE AMBIGUOUS CASE: the connection died after the commit and before
      // its `complete` reached us. The clientId was minted before this call, so
      // the row is either there or not. Found, the add happened; reporting it
      // lost would have the person compose again under a new clientId, and the
      // server (which deduplicates on (author, client_id)) could not tell the
      // two messages are one.
      if (!this.faults.neverCompletes) {
        const found = await this.find(entry.clientId).catch(() => undefined)
        if (found) return found
      }
      throw e
    }
  }

  private async find(clientId: Uuid): Promise<OutboxEntry | undefined> {
    const db = await this.conn.db()
    const tx = db.transaction(STORE, 'readonly')
    const req = tx.objectStore(STORE).get(clientId)
    return this.done(tx, () => req.result as OutboxEntry | undefined)
  }

  async put(entry: OutboxEntry): Promise<void> {
    const tx = await this.write()
    const put = tx.objectStore(STORE).put(entry)
    if (this.faults.neverCompletes) put.onsuccess = () => tx.abort()
    return this.done(tx, () => undefined)
  }

  async update(clientId: Uuid, mutate: (e: OutboxEntry) => void): Promise<OutboxEntry | undefined> {
    const tx = await this.write()
    const store = tx.objectStore(STORE)
    let next: OutboxEntry | undefined
    const get = store.get(clientId)
    get.onsuccess = () => {
      const held = get.result as OutboxEntry | undefined
      if (!held) return
      mutate(held)
      next = held
      store.put(held)
    }
    return this.done(tx, () => next)
  }

  async delete(clientId: Uuid): Promise<void> {
    const tx = await this.write()
    tx.objectStore(STORE).delete(clientId)
    return this.done(tx, () => undefined)
  }

  async list(): Promise<OutboxEntry[]> {
    const db = await this.conn.db()
    const tx = db.transaction(STORE, 'readonly')
    const req = tx.objectStore(STORE).getAll()
    return this.done(tx, () => (req.result as OutboxEntry[]).sort(byOrder))
  }

  close(): void {
    this.conn.close()
  }
}
