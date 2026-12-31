/* What this client marks read, when it sends `read`, what the badge counts and
 * where the "N NEW" rule sits (CANT-454 under CANT-450).
 *
 * THE DEFINITION IS schema/vectors/read-mark.json, not this file. Its `note`
 * states the rule and `readmark.test.ts` runs every one of its cases against
 * this code; the numbers in the comments below are the note's. The Dart client
 * implements the same table (CANT-455).
 *
 * NO VUE AND NO DOM. What the screen knows comes in through `setShown`,
 * `setFront` and `setVisible` (`Thread.vue` feeds them, a test drives them
 * directly), and what the server said comes in through the host. */

export const DWELL_MS = 1000
export const SEND_INTERVAL_MS = 2000

export interface ReadRecord {
  firstUnreadSeq?: number
  headSeq: number
}

export interface ReadMessage {
  seq: number
  authorId: string
}

export interface NewRule {
  /** The seq the rule sits above. */
  before: number
  count: number
}

export interface Holding {
  record: ReadRecord | undefined
  /** The server messages held for the conversation, in any order. */
  messages: readonly ReadMessage[]
  me: string
}

export interface LinkState {
  ready: boolean
  caughtUp: boolean
  tokenRefused: boolean
}

export interface ReadHost {
  held(conversationId: string): Holding
  link(): LinkState
  catchUp(): void
  send(conversationId: string, upToSeq: number): void
  now(): number
  setTimeout(fn: () => void, ms: number): unknown
  clearTimeout(handle: unknown): void
  /** A badge or a rule may have changed. */
  changed(): void
}

/** Rule 1: F, the first unread. */
export function firstUnread({ record, messages, me }: Holding): number | undefined {
  if (!record) return undefined
  if (record.firstUnreadSeq !== undefined) return record.firstUnreadSeq
  let first: number | undefined
  for (const m of messages) {
    if (m.authorId !== me && m.seq > record.headSeq && (first === undefined || m.seq < first)) first = m.seq
  }
  return first
}

/** The held messages from others at or above F and above `above`. With no
 *  `above` this is what the rule counts; above L it is the badge (rule 2). */
export function unreadMessages(holding: Holding, above = 0): ReadMessage[] {
  const first = firstUnread(holding)
  if (first === undefined) return []
  return holding.messages.filter((m) => m.authorId !== holding.me && m.seq >= first && m.seq > above)
}

/** Rule 4: the highest seen seq, cut back to the end of the unbroken run of
 *  held seqs that starts where the unread could start. Undefined when that
 *  first seq is not held. */
export function markFor({ record, messages }: Holding, seen: number): number | undefined {
  if (!record) return undefined
  const start = record.firstUnreadSeq ?? record.headSeq + 1
  const seqs = new Set(messages.map((m) => m.seq))
  if (!seqs.has(start)) return undefined
  let end = start
  while (end < seen && seqs.has(end + 1)) end++
  return Math.min(seen, end)
}

/** A thread follows an arrival only when it is already at the bottom, or the
 *  message is the reader's own. */
export function followsArrival(atBottom: boolean, arrived: readonly { authorId: string }[], me: string): boolean {
  return atBottom || arrived.some((m) => m.authorId === me)
}

/** The "↓ N NEW" pill (CANT-474): the messages from others past `reached`, the
 *  furthest seq this visit has had on screen, in seq order. A view of the
 *  scroll position only: it has no part in any mark. */
export function notReached<M extends ReadMessage>(messages: readonly M[], me: string, reached: number): M[] {
  return messages.filter((m) => m.authorId !== me && m.seq > reached).sort((a, b) => a.seq - b.seq)
}

interface Visit {
  id: string
  settled: boolean
  /** A catch-up this visit asked for has not completed. */
  asked: boolean
  /** An ask was withheld for a refused token. */
  owed: boolean
  /** The highest seq on screen and in front for DWELL_MS. */
  seen: number
  /** When each visible seq above `seen` started its count. */
  since: Map<number, number>
  rule: NewRule | null
}

export class ReadMarks {
  /** L, per conversation (rule 2). Memory only. */
  private high = new Map<string, number>()
  private lastSent = new Map<string, number>()
  private heldBack = new Map<string, unknown>()
  /** The value a `read` has already carried during the catch-up now in flight. */
  private sentInCatchUp = new Map<string, number>()
  private visit: Visit | null = null
  private visible = new Set<number>()
  private shown = false
  private front = false
  private dwellTimer: unknown = null
  private wasReady = false
  private wasDone = false

  constructor(private readonly host: ReadHost) {}

  /* ── what the screen knows ─────────────────────────────────────────── */

  open(conversationId: string): void {
    if (this.visit?.id === conversationId) return
    this.leave()
    this.visit = { id: conversationId, settled: false, asked: false, owed: false, seen: 0, since: new Map(), rule: null }
    this.drawRule()
    if (this.onScreen()) this.unsettle()
    this.host.changed()
  }

  leave(): void {
    const v = this.visit
    if (!v) return
    this.stopDwell()
    this.visit = null
    this.visible = new Set()
    // Rule 6: a value held back for the interval goes now.
    if (this.heldBack.has(v.id)) {
      this.cancelHeldBack(v.id)
      if (this.host.link().ready) this.transmit(v.id)
    }
    this.host.changed()
  }

  setShown(shown: boolean): void {
    this.screenChanged(() => (this.shown = shown))
  }

  setFront(front: boolean): void {
    this.screenChanged(() => (this.front = front))
  }

  /** REPLACES the server messages whose bottom edge is in the viewport. */
  setVisible(conversationId: string, seqs: readonly number[]): void {
    if (this.visit?.id !== conversationId) return
    this.visible = new Set(seqs)
    this.count()
  }

  /* ── what the server said ──────────────────────────────────────────── */

  /** The held messages or records changed. */
  heldChanged(): void {
    if (this.visit) {
      if (!this.visit.settled) this.drawRule()
      this.takeMark()
    }
    this.host.changed()
  }

  /** The transport's status may have changed (rules 5 and 7). */
  linkChanged(): void {
    const { ready } = this.host.link()
    const becameReady = ready && !this.wasReady
    this.wasReady = ready
    // What went on a session since lost may never have arrived.
    if (!ready || becameReady) this.sentInCatchUp.clear()
    if (this.visit) {
      if (becameReady) this.unsettle()
      else if (this.visit.owed && !this.host.link().tokenRefused) this.ask()
    }
    // Read again: an ask moves the status, and may re-enter this method.
    const link = this.host.link()
    const done = link.ready && link.caughtUp
    const completed = done && !this.wasDone
    this.wasDone = done
    const v = this.visit
    if (done && v?.asked) {
      this.drawRule()
      v.asked = false
      v.settled = true
      this.host.changed()
    }
    if (completed) this.resend()
  }

  /** Rule 9, for a wiped journal. */
  wipe(): void {
    for (const id of [...this.heldBack.keys()]) this.cancelHeldBack(id)
    this.high.clear()
    this.lastSent.clear()
    this.sentInCatchUp.clear()
    this.stopDwell()
    if (this.visit) {
      this.visit.seen = 0
      this.visit.rule = null
      this.count()
    }
    this.host.changed()
  }

  /** Rule 9, for an account change: the visit goes too. */
  reset(): void {
    this.visit = null
    this.visible = new Set()
    this.wasReady = false
    this.wasDone = false
    this.wipe()
  }

  /* ── what is drawn ─────────────────────────────────────────────────── */

  badge(conversationId: string): number {
    return unreadMessages(this.host.held(conversationId), this.high.get(conversationId)).length
  }

  /** The first held message the badge counts (CANT-483): the first unread from
   *  others above L. Undefined when there is none. A view of the record only. */
  firstUnreadSeq(conversationId: string): number | undefined {
    const unread = unreadMessages(this.host.held(conversationId), this.high.get(conversationId))
    return unread.length ? unread.reduce((low, m) => Math.min(low, m.seq), Infinity) : undefined
  }

  rule(conversationId: string): NewRule | null {
    return this.visit?.id === conversationId ? this.visit.rule : null
  }

  /* ── inside ────────────────────────────────────────────────────────── */

  private onScreen(): boolean {
    return this.shown && this.front
  }

  private screenChanged(change: () => void): void {
    const was = this.onScreen()
    change()
    if (this.onScreen() === was) return
    if (!was) {
      if (this.visit) this.unsettle()
      this.count()
    } else {
      // A break starts every count again; the visit stays settled.
      this.stopDwell()
    }
    this.host.changed()
  }

  private unsettle(): void {
    if (!this.visit) return
    this.visit.settled = false
    this.drawRule()
    this.ask()
  }

  private ask(): void {
    const v = this.visit
    if (!v) return
    if (this.host.link().tokenRefused) {
      v.owed = true
      v.asked = false
      return
    }
    v.owed = false
    v.asked = true
    this.wasDone = false
    this.host.catchUp()
  }

  /** Rule 8: while unsettled the rule follows the record; with nothing unread
   *  whatever is drawn stays. */
  private drawRule(): void {
    const v = this.visit
    if (!v) return
    const unread = unreadMessages(this.host.held(v.id))
    if (unread.length === 0) return
    v.rule = { before: unread.reduce((low, m) => Math.min(low, m.seq), Infinity), count: unread.length }
  }

  private stopDwell(): void {
    if (this.dwellTimer !== null) this.host.clearTimeout(this.dwellTimer)
    this.dwellTimer = null
    this.visit?.since.clear()
  }

  /** Rule 3: keep one start time per visible seq, and one timer for the next. */
  private count(): void {
    const v = this.visit
    if (!v || !this.onScreen()) return
    const now = this.host.now()
    for (const seq of v.since.keys()) if (!this.visible.has(seq)) v.since.delete(seq)
    for (const seq of this.visible) if (seq > v.seen && !v.since.has(seq)) v.since.set(seq, now)
    this.arm()
  }

  private arm(): void {
    const v = this.visit!
    if (this.dwellTimer !== null) this.host.clearTimeout(this.dwellTimer)
    this.dwellTimer = null
    if (v.since.size === 0) return
    const next = Math.min(...v.since.values()) + DWELL_MS
    this.dwellTimer = this.host.setTimeout(() => this.dwelt(), Math.max(0, next - this.host.now()))
  }

  private dwelt(): void {
    this.dwellTimer = null
    const v = this.visit
    if (!v) return
    const now = this.host.now()
    let seen = v.seen
    for (const [seq, since] of v.since) if (now - since >= DWELL_MS) seen = Math.max(seen, seq)
    for (const seq of v.since.keys()) if (seq <= seen) v.since.delete(seq)
    const advanced = seen > v.seen
    v.seen = seen
    this.arm()
    if (advanced) {
      this.takeMark()
      this.host.changed()
    }
  }

  private takeMark(): void {
    const v = this.visit
    if (!v || v.seen === 0) return
    const holding = this.host.held(v.id)
    const first = firstUnread(holding)
    const mark = markFor(holding, v.seen)
    if (first === undefined || mark === undefined) return
    if (mark < first || mark <= (this.high.get(v.id) ?? 0)) return
    this.high.set(v.id, mark)
    if (v.settled) this.request(v.id)
  }

  /** Rule 7: the server evidently does not hold these. One completed catch-up
   *  sends a mark once, so not again where a page of it advanced the mark in a
   *  settled visit, which sent it at once. */
  private resend(): void {
    for (const [id, mark] of this.high) {
      const first = firstUnread(this.host.held(id))
      if (first !== undefined && first <= mark && this.sentInCatchUp.get(id) !== mark) this.request(id)
    }
    this.sentInCatchUp.clear()
  }

  /** Rule 6: nothing with no session ready, or while the open visit is not
   *  settled, whichever conversation the mark is for. */
  private maySend(): boolean {
    return this.host.link().ready && (this.visit?.settled ?? true)
  }

  /** Rule 6: at most one `read` per conversation per interval, newest only. */
  private request(conversationId: string): void {
    if (!this.maySend() || this.heldBack.has(conversationId)) return
    const last = this.lastSent.get(conversationId)
    const wait = last === undefined ? 0 : last + SEND_INTERVAL_MS - this.host.now()
    if (wait <= 0) return this.transmit(conversationId)
    this.heldBack.set(
      conversationId,
      this.host.setTimeout(() => {
        this.heldBack.delete(conversationId)
        if (this.maySend()) this.transmit(conversationId)
      }, wait),
    )
  }

  private transmit(conversationId: string): void {
    const mark = this.high.get(conversationId)
    if (mark === undefined) return
    this.lastSent.set(conversationId, this.host.now())
    if (!this.host.link().caughtUp) this.sentInCatchUp.set(conversationId, mark)
    this.host.send(conversationId, mark)
  }

  private cancelHeldBack(conversationId: string): void {
    this.host.clearTimeout(this.heldBack.get(conversationId))
    this.heldBack.delete(conversationId)
  }
}
