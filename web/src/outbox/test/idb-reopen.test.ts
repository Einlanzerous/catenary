/* CANT-488: the outbox's own IndexedDB connection (`catenary-outbox`) closed
 * under a running tab is reopened by the next use, as CANT-408 did for
 * `catenary`. Against fake-indexeddb. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { IDBFactory, IDBKeyRange as FakeKeyRange, forceCloseDatabase } from 'fake-indexeddb'
import { IdbOutboxStore, OUTBOX_DB } from '../idb-store'
import { Outbox } from '../outbox'
import { CatenaryConnection, ReloadNeeded } from '../../transport/db'
import type { OutboxEntry, OutboxTransport } from '../types'
import type { Uuid } from '@/wire/generated'

const ACCOUNT = '00000000-0000-4000-8000-0000000000aa' as Uuid
const CONV = '00000000-0000-4000-8000-0000000000bb' as Uuid
const id = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}` as Uuid

const draft = (n: number): Omit<OutboxEntry, 'order'> => ({
  v: 1, clientId: id(n), accountId: ACCOUNT, conversationId: CONV, composedAt: '2026-12-30T00:00:00.000Z',
  text: `m${n}`, status: 'pending', attempts: 0, internalRetries: 0, reuploads: 0,
})

const kill = (db: IDBDatabase) => forceCloseDatabase(db as never)

/** A factory that remembers its connections and can make a readwrite
 *  transaction misbehave once: `abort` (never committed) or `lostAck` (it
 *  commits, then the page is told it aborted — the connection died between). */
function rig() {
  const real = new IDBFactory()
  const opened: IDBDatabase[] = []
  const mode = { next: null as null | 'abort' | 'lostAck' }
  const factory = new Proxy(real, {
    get(target, prop) {
      if (prop !== 'open') return Reflect.get(target, prop).bind?.(target) ?? Reflect.get(target, prop)
      return (name: string, version?: number) => {
        const req = target.open(name, version)
        req.addEventListener('success', () => {
          const db = req.result
          opened.push(db)
          const tx = db.transaction.bind(db)
          db.transaction = ((...a: Parameters<IDBDatabase['transaction']>) => {
            const t = tx(...a)
            const m = mode.next
            if (m && a[1] === 'readwrite') {
              mode.next = null
              if (m === 'abort') queueMicrotask(() => t.abort())
              else {
                Object.defineProperty(t, 'oncomplete', { set() {}, get: () => null })
                t.addEventListener('complete', () => {
                  kill(db)
                  ;(t.onabort as (e: Event) => void)?.(new Event('abort'))
                })
              }
            }
            return t
          }) as IDBDatabase['transaction']
        })
        return req
      }
    },
  }) as IDBFactory
  return { real, factory, opened, mode }
}

const open = (factory: IDBFactory) => IdbOutboxStore.open({ factory, keyRange: FakeKeyRange })

test('a forced close is reopened: the next add, update, list and delete work, and nothing is lost', async () => {
  const { factory, opened } = rig()
  const store = await open(factory)
  await store.add(draft(1))
  kill(opened[0])
  const two = await store.add(draft(2))
  assert.equal(two.order, 2, 'the first row survived the reopen')
  kill(opened[opened.length - 1])
  await store.update(id(1), (e) => void (e.attempts = 3))
  kill(opened[opened.length - 1])
  assert.deepEqual((await store.list()).map((e) => [e.clientId, e.attempts]), [[id(1), 3], [id(2), 0]])
  await store.delete(id(1))
  assert.equal((await store.list()).length, 1)
  store.close()
})

test('an add whose transaction aborted in flight is not reported saved', async () => {
  const { factory, mode } = rig()
  const store = await open(factory)
  mode.next = 'abort'
  await assert.rejects(store.add(draft(1)))
  assert.deepEqual(await store.list(), [])
  store.close()
})

test('an add that committed but whose completion was never seen is found by its clientId, not reported lost', async () => {
  const { factory, mode } = rig()
  const store = await open(factory)
  mode.next = 'lostAck'
  const got = await store.add(draft(1))
  assert.equal(got.clientId, id(1))
  assert.equal(got.order, 1)
  // One row: the person is not left to compose it again under a second clientId.
  assert.equal((await store.list()).length, 1)
  store.close()
})

test('an old tab asks for a reload once another tab has upgraded the database, and writes nothing', async () => {
  const { real, factory } = rig()
  const store = await open(factory)
  await store.add(draft(1))
  const upgraded = await new Promise<IDBDatabase>((resolve, reject) => {
    const req = real.open(OUTBOX_DB, 2)
    req.onupgradeneeded = () => req.result.createObjectStore('later')
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error)
  })
  await assert.rejects(store.add(draft(2)), ReloadNeeded)
  await assert.rejects(store.list(), ReloadNeeded)
  await assert.rejects(store.update(id(1), () => {}), ReloadNeeded)
  const rows = await new Promise<unknown[]>((resolve) => {
    const tx = upgraded.transaction('outbox', 'readonly')
    const r = tx.objectStore('outbox').getAll()
    tx.oncomplete = () => resolve(r.result)
  })
  assert.equal(rows.length, 1)
  upgraded.close()
})

test('a database cleared under the tab comes back with the outbox’s messages in it, and a new add does not collide', async () => {
  const { real, factory } = rig()
  const store = await open(factory)
  const transport: OutboxTransport = { isReady: () => false, isTerminal: () => false, sendFrame() {}, subscribe: () => () => {} }
  let n = 100
  const outbox = await Outbox.open({ store, transport, accountId: ACCOUNT, channel: null, mintId: () => id(n++) })
  await outbox.compose({ conversationId: CONV, text: 'one' })
  await outbox.compose({ conversationId: CONV, text: 'two' })
  await new Promise<void>((resolve) => {
    real.deleteDatabase(OUTBOX_DB).onsuccess = () => resolve()
  })
  const three = await outbox.compose({ conversationId: CONV, text: 'three' })
  assert.equal(three.order, 3, 'ordered after the two that were refilled')
  assert.deepEqual((await store.list()).map((e) => e.text), ['one', 'two', 'three'])
  assert.deepEqual(outbox.view().items.map((i) => i.entry.text), ['one', 'two', 'three'])
  outbox.close()
  store.close()
})

test('a database cleared under an idle tab is refilled at once, not at the next use', async () => {
  const { real, factory } = rig()
  const store = await open(factory)
  const transport: OutboxTransport = { isReady: () => false, isTerminal: () => false, sendFrame() {}, subscribe: () => () => {} }
  const outbox = await Outbox.open({ store, transport, accountId: ACCOUNT, channel: null, mintId: () => id(1) })
  await outbox.compose({ conversationId: CONV, text: 'one' })
  await new Promise<void>((resolve) => {
    real.deleteDatabase(OUTBOX_DB).onsuccess = () => resolve()
  })
  // Nothing touches the store; a second connection reads what is durable.
  await new Promise((r) => setTimeout(r, 50))
  const other = await open(real)
  assert.deepEqual((await other.list()).map((e) => e.text), ['one'])
  other.close()
  outbox.close()
  store.close()
})

test('a row discarded in another tab is not brought back when this tab reopens', async () => {
  const { factory, opened } = rig()
  const store = await open(factory)
  const transport: OutboxTransport = { isReady: () => false, isTerminal: () => false, sendFrame() {}, subscribe: () => () => {} }
  const outbox = await Outbox.open({ store, transport, accountId: ACCOUNT, channel: null, mintId: () => id(1) })
  await outbox.compose({ conversationId: CONV, text: 'one' })
  const b = await open(factory)
  kill(opened[0])
  await b.delete(id(1))
  await new Promise((r) => setTimeout(r, 50))
  assert.deepEqual(await store.list(), [], 'the discard stands')
  b.close()
  outbox.close()
  store.close()
})

test('a connection that dies while its reopen is being prepared is not installed dead', async () => {
  const { factory, opened } = rig()
  let killed = false
  const conn = await CatenaryConnection.open({
    factory,
    name: 'x',
    steps: [(d) => void d.createObjectStore('s')],
    afterReopen: async (db) => {
      if (killed) return
      killed = true
      kill(db)
    },
  })
  kill(opened[0])
  const db = await conn.db()
  const tx = db.transaction('s', 'readonly')
  assert.ok(tx, 'a live handle')
  conn.close()
})
