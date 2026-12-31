/* The versioned open of CANT-35's own IndexedDB database, `catenary`. The
 * browser's counterpart of internal/client/journal.go's storage, which in Go is
 * a struct in memory and here is a database on disk.
 *
 * THIS IS THE ONLY CODE THAT OPENS `catenary`, and the database holds only
 * CANT-35's stores: `credential` (CANT-31 §2 and §3 require it durable), and
 * the journal's five (CANT-169, idb-journal.ts). CANT-36's outbox lives in its
 * own database, so the two never bump one version.
 *
 * A CONNECTION IS NOT FOR LIFE (CANT-408). It is closed under a running tab by
 * another tab's `versionchange` (so that tab can upgrade) or by the browser
 * (`close`, e.g. site data cleared). `CatenaryConnection` is what the stores
 * hold: `db()` hands out a live handle and reopens a dead one. A reopen that
 * meets a NEWER stored schema (VersionError) is the one case it does not
 * paper over: this tab's code is older than the data, so it throws
 * `ReloadNeeded` and keeps throwing it, rather than write through the old
 * schema.
 *
 * AN UPGRADE IS A STEP APPENDED TO `UPGRADES`, never an edit to one already
 * shipped: the database's version is the list's length, and `onupgradeneeded`
 * runs exactly the steps between the stored version and that one, in order,
 * inside the one versionchange transaction.
 */

export const CATENARY_DB = 'catenary'
export const CREDENTIAL_STORE = 'credential'

/** The journal's stores (CANT-169). Messages, conversations and users are held
 *  as wire JSON keyed by `id`; `journal` holds the cursor and the wipe count,
 *  one record each, keyed by `key`; `counted` is the evidence log, keyed by
 *  its position `n`. */
export const MESSAGES_STORE = 'messages'
export const CONVERSATIONS_STORE = 'conversations'
export const USERS_STORE = 'users'
export const JOURNAL_STORE = 'journal'
export const COUNTED_STORE = 'counted'
export const JOURNAL_STORES = [MESSAGES_STORE, CONVERSATIONS_STORE, USERS_STORE, JOURNAL_STORE, COUNTED_STORE] as const

/** One upgrade step: runs once, inside the versionchange transaction. */
export type UpgradeStep = (db: IDBDatabase, tx: IDBTransaction) => void

export const UPGRADES: readonly UpgradeStep[] = [
  // 1 · the credential: one record per device, keyed by its id (CANT-31 §2).
  (db) => {
    db.createObjectStore(CREDENTIAL_STORE, { keyPath: 'deviceId' })
  },
  // 2 · the durable journal (CANT-169): cursor, messages, conversations, users
  // and the evidence log, written one transaction per page.
  (db) => {
    db.createObjectStore(MESSAGES_STORE, { keyPath: 'id' })
    db.createObjectStore(CONVERSATIONS_STORE, { keyPath: 'id' })
    db.createObjectStore(USERS_STORE, { keyPath: 'id' })
    db.createObjectStore(JOURNAL_STORE, { keyPath: 'key' })
    db.createObjectStore(COUNTED_STORE, { keyPath: 'n' })
  },
]

export interface OpenCatenaryDbOptions {
  /** Default: `globalThis.indexedDB`. Tests pass fake-indexeddb's. */
  factory?: IDBFactory
  /** Default: `catenary`. */
  name?: string
  /** Default: `UPGRADES`. A test passes a longer list to exercise a bump. */
  steps?: readonly UpgradeStep[]
}

/** The stored schema is newer than this tab's code (another tab upgraded it),
 *  or the connection was closed for one. Only a reload helps. */
export class ReloadNeeded extends Error {
  constructor() {
    super('catenary db: the database was upgraded by a newer version of the app; reload this tab')
    this.name = 'ReloadNeeded'
  }
}

/** A use of a connection its owner closed. */
export class ConnectionClosed extends Error {
  constructor() {
    super('catenary db: the connection is closed')
    this.name = 'ConnectionClosed'
  }
}

/** Opens `catenary` at `steps.length`, running each missing step once. */
export function openCatenaryDb(opts: OpenCatenaryDbOptions = {}): Promise<IDBDatabase> {
  return openWith(opts, () => {})
}

function openWith(
  opts: OpenCatenaryDbOptions,
  onDead: (newVersion: number | null) => void,
  onUpgrade: (oldVersion: number) => void = () => {},
): Promise<IDBDatabase> {
  const factory = opts.factory ?? globalThis.indexedDB
  const steps = opts.steps ?? UPGRADES
  return new Promise((resolve, reject) => {
    if (!factory) {
      reject(new Error('catenary db: no IndexedDB in this context'))
      return
    }
    const req = factory.open(opts.name ?? CATENARY_DB, steps.length)
    req.onupgradeneeded = (ev) => {
      const db = req.result
      const tx = req.transaction!
      onUpgrade(ev.oldVersion)
      for (let v = ev.oldVersion; v < steps.length; v++) steps[v](db, tx)
    }
    req.onsuccess = () => {
      const db = req.result
      // ANOTHER TAB IS UPGRADING: step aside rather than block it.
      db.onversionchange = (ev) => {
        db.close()
        onDead(ev.newVersion)
      }
      // The browser closed it (the forced flag): no versionchange came first.
      db.onclose = () => onDead(null)
      resolve(db)
    }
    req.onerror = () => reject(req.error ?? new Error('catenary db: open failed'))
    req.onblocked = () => {
      // An older connection in another tab has not closed yet; its
      // onversionchange closes it, and this request then proceeds.
    }
  })
}

/**
 * What a store holds instead of an `IDBDatabase`. `db()` resolves a live
 * handle: the current one, or, once it has died, ONE reopen shared by every
 * caller waiting. A write in flight when the connection died is not rescued
 * here: its transaction aborts and its own promise rejects.
 */
export interface ConnectionOptions extends OpenCatenaryDbOptions {
  /** Runs on a freshly REOPENED handle, before anyone is handed it. `created`
   *  is true when this very open made the database (it did not exist: cleared
   *  or deleted under the tab), which is the only time a store may put back
   *  what it holds in memory; an empty database that this open did not create
   *  was emptied by someone's delete. A throw fails the reopen, and the next
   *  use tries again. */
  afterReopen?: (db: IDBDatabase, created: boolean) => Promise<void>
  /** Reopen at once when the connection dies (unless only a reload helps),
   *  instead of at the next use. For a store whose memory must be put back
   *  into a cleared database before a reload can lose it. */
  eager?: boolean
}

export class CatenaryConnection {
  private current: IDBDatabase | null
  private reopening: Promise<IDBDatabase> | null = null
  private reload = false
  private closed = false

  private constructor(private readonly opts: ConnectionOptions, first: IDBDatabase) {
    this.current = first
  }

  static async open(opts: ConnectionOptions = {}): Promise<CatenaryConnection> {
    let conn: CatenaryConnection | null = null
    let died: number | null | undefined
    const first = await openWith(opts, (v) => (conn ? conn.died(first, v) : (died = v)))
    conn = new CatenaryConnection(opts, first)
    if (died !== undefined) conn.died(first, died)
    return conn
  }

  private died(db: IDBDatabase, newVersion: number | null): void {
    if (this.current !== db) return
    this.current = null
    // A schema newer than ours: reopening at ours can only fail, and a tab
    // running old code must not write through it afterward.
    if (newVersion !== null && newVersion > (this.opts.steps ?? UPGRADES).length) this.reload = true
    else if (this.opts.eager && !this.closed) void this.db().catch(() => {})
  }

  /** A live handle, reopening a dead one. Rejects `ReloadNeeded` for ever once
   *  the stored schema is newer than this tab's, and `ConnectionClosed` after
   *  `close()`. */
  db(): Promise<IDBDatabase> {
    if (this.closed) return Promise.reject(new ConnectionClosed())
    if (this.reload) return Promise.reject(new ReloadNeeded())
    if (this.current) return Promise.resolve(this.current)
    if (!this.reopening) this.reopening = this.reopen().finally(() => (this.reopening = null))
    return this.reopening
  }

  /** One reopen. A handle that dies while `afterReopen` runs is not installed:
   *  its death is recorded here and the open is tried again (a few times), or
   *  asks for a reload when it was for a newer schema. */
  private async reopen(): Promise<IDBDatabase> {
    const max = (this.opts.steps ?? UPGRADES).length
    for (let attempt = 0; attempt < 3; attempt++) {
      let created = false
      let installed = false
      let death: { newVersion: number | null } | null = null
      let opened: IDBDatabase | null = null
      try {
        opened = await openWith(
          this.opts,
          (v) => {
            if (installed && opened) this.died(opened, v)
            else death = { newVersion: v }
          },
          (old) => (created = old === 0),
        )
      } catch (e) {
        if ((e as { name?: string } | null)?.name === 'VersionError') {
          this.reload = true
          throw new ReloadNeeded()
        }
        throw e
      }
      if (this.closed) {
        opened.close()
        throw new ConnectionClosed()
      }
      if (this.opts.afterReopen) {
        try {
          await this.opts.afterReopen(opened, created)
        } catch (e) {
          opened.close()
          throw e
        }
      }
      if (this.closed) {
        opened.close()
        throw new ConnectionClosed()
      }
      const dead = death as { newVersion: number | null } | null
      if (dead) {
        if (dead.newVersion !== null && dead.newVersion > max) {
          this.reload = true
          throw new ReloadNeeded()
        }
        continue
      }
      installed = true
      this.current = opened
      return opened
    }
    throw new Error('catenary db: the connection kept closing while it was reopened')
  }

  /** Closes the connection for good. */
  close(): void {
    this.closed = true
    this.current?.close()
    this.current = null
  }
}
