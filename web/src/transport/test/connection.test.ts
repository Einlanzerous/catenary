/* CANT-408: a connection closed under a running tab (another tab's
 * versionchange, or the browser's forced `close`) is reopened by the next use,
 * unless the stored schema is now newer than this tab's code, in which case the
 * honest answer is a reload and nothing is written through the old schema. */

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { IDBFactory, forceCloseDatabase } from 'fake-indexeddb'
import { enrollCredential, IdbCredentialStore } from '../credential-store'
import { CatenaryConnection, ReloadNeeded, UPGRADES, openCatenaryDb } from '../db'
import { IdbJournal, JournalStale, JournalWriteAborted } from '../idb-journal'
import { browserLock } from '../seams'
import { enrolled } from './credential-harness'
import { bootstrapPage, message } from './harness'

const kill = (db: IDBDatabase) => forceCloseDatabase(db as never)

const T0 = Date.UTC(2026, 8, 29, 12, 0, 0)

/** A factory that remembers every connection it opened, so a test can kill one. */
function recording() {
  const real = new IDBFactory()
  const opened: IDBDatabase[] = []
  const factory = new Proxy(real, {
    get(target, prop) {
      if (prop !== 'open') return Reflect.get(target, prop).bind?.(target) ?? Reflect.get(target, prop)
      return (name: string, version?: number) => {
        const req = target.open(name, version)
        req.addEventListener('success', () => opened.push(req.result))
        return req
      }
    },
  }) as IDBFactory
  return { factory, opened }
}

const newerSteps = [...UPGRADES, (d: IDBDatabase) => void d.createObjectStore('later')]

test('a forced close (the `close` event) is reopened: the next credential read and update work', async () => {
  const { factory, opened } = recording()
  const store = await IdbCredentialStore.open({ factory })
  await enrollCredential(store, browserLock(), enrolled(T0))
  kill(opened[0])
  const held = await store.read()
  assert.equal(held?.deviceId, enrolled(T0).deviceId)
  await store.update((h) => ({ write: { ...h!, accessToken: 'a2' }, result: undefined }))
  assert.equal((await store.read())?.accessToken, 'a2')
  assert.equal(opened.length, 2, 'one reopen, not one per call')
  store.close()
})

test('callers waiting on a dead connection share one reopen', async () => {
  const { factory, opened } = recording()
  const store = await IdbCredentialStore.open({ factory })
  await enrollCredential(store, browserLock(), enrolled(T0))
  kill(opened[0])
  await Promise.all([store.read(), store.read(), store.read()])
  assert.equal(opened.length, 2)
  store.close()
})

test('a versionchange to a NEWER schema closes without blocking it, and this tab then asks for a reload', async () => {
  const { factory } = recording()
  const store = await IdbCredentialStore.open({ factory })
  await enrollCredential(store, browserLock(), enrolled(T0))
  const journal = await IdbJournal.open({ factory })
  // Another tab's newer code upgrades: the open must not hang on this tab.
  const upgraded = await openCatenaryDb({ factory, steps: newerSteps })
  assert.equal(upgraded.version, 3)
  await assert.rejects(store.read(), ReloadNeeded)
  await assert.rejects(store.update(() => ({ write: enrolled(T0), result: undefined })), ReloadNeeded)
  // Nothing was written through the old schema, and the answer is sticky.
  const check = await new Promise<unknown[]>((resolve, reject) => {
    const tx = upgraded.transaction('credential', 'readonly')
    const r = tx.objectStore('credential').getAll()
    tx.oncomplete = () => resolve(r.result)
    tx.onerror = () => reject(tx.error)
  })
  assert.equal(check.length, 1)
  await assert.rejects(store.read(), ReloadNeeded)
  await assert.rejects(journal.claim('00000000-0000-4000-8000-000000000001'), ReloadNeeded)
  upgraded.close()
})

test('a write in flight when the browser kills the connection is not reported saved, and the next one reopens', async () => {
  // fake-indexeddb lets a force-closed connection finish its open transactions;
  // a browser aborts them. The seam aborts the transaction as the close lands.
  const { factory, opened } = recording()
  let armed = true
  const journal = await IdbJournal.open({
    factory,
    midWrite: (tx) => {
      if (!armed) return
      armed = false
      kill(opened[0])
      tx.abort()
    },
  })
  const owner = '00000000-0000-4000-8000-000000000001'
  await assert.rejects(journal.claim(owner), JournalWriteAborted)
  const stored = await openCatenaryDb({ factory })
  const owned = await new Promise<unknown>((resolve) => {
    const r = stored.transaction('journal', 'readonly').objectStore('journal').get('owner')
    r.onsuccess = () => resolve(r.result)
  })
  stored.close()
  assert.equal(owned, undefined, 'the aborted claim left nothing behind')
  await journal.claim(owner)
  assert.ok(opened.length >= 2)
  journal.close()
})

test('a journal write after a forced close reopens and lands; a closed store stays closed', async () => {
  const { factory, opened } = recording()
  const journal = await IdbJournal.open({ factory })
  kill(opened[0])
  await journal.claim('00000000-0000-4000-8000-000000000001')
  assert.equal(opened.length, 2)
  journal.close()
  await assert.rejects(journal.claim('00000000-0000-4000-8000-000000000002'))
})

test('a database deleted under the tab is reopened empty, not left dead', async () => {
  const factory = new IDBFactory()
  const conn = await CatenaryConnection.open({ factory })
  const first = await conn.db()
  const gone = new Promise<void>((resolve) => {
    const req = factory.deleteDatabase('catenary')
    req.onsuccess = () => resolve()
  })
  await gone
  const again = await conn.db()
  assert.notEqual(again, first)
  assert.ok(again.objectStoreNames.contains('credential'))
  conn.close()
})

test('a journal over a database cleared under the tab refuses its next write as stale, and never stores its old cursor over no history', async () => {
  const factory = new IDBFactory()
  const faults = { cursorOnLiveFrames: false, dedupeByLogSeq: false, keepHeldConversation: false }
  const journal = await IdbJournal.open({ factory })
  await journal.applyPage(bootstrapPage(3, [message(1), message(2), message(3)]), faults)
  assert.equal(journal.cursor(), 3)
  await new Promise<void>((resolve) => {
    factory.deleteDatabase('catenary').onsuccess = () => resolve()
  })
  await assert.rejects(journal.applyPage(bootstrapPage(4, [message(4)]), faults), JournalStale)
  assert.equal(journal.cursor(), null, 'the mirror reloaded what the database holds: nothing')
  assert.equal(journal.messageCount(), 0)
  journal.close()
  const reopened = await IdbJournal.open({ factory })
  assert.equal(reopened.cursor(), null)
  reopened.close()
})
