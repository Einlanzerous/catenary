/* The way back after a jump (CANT-483, canvas section 05, NEW-02, M-NEW-02).
 *
 * Pure rules, so each ruling of the plan on CANT-479 is one function and one
 * test, with no pane. `Thread.vue` measures; the store holds; this decides. A
 * reading place is a server message and where its bottom edge sat, never a raw
 * scrollTop: a message and an offset survive a width change, a scrollTop does
 * not. Nothing here has any part in what is marked read. */

/** The bottom-most server message on screen, and how far its bottom edge sat
 *  above the pane's bottom edge (negative when it runs past it). */
export interface Place {
  messageId: string
  offset: number
}

/** What a jump proposes to come back to, before the pane says whether it moved. */
export interface Proposal {
  conversationId: string
  /** The message the jump went to: the row that draws the control above 900px. */
  target: string
  place: Place
  /** The time the label shows: an ISO stamp, drawn with `clock`. */
  at: string
}

export type ReturnPoint = Proposal

/** The pixels two offsets may differ by and still be the same place. */
export const PLACE_TOLERANCE_PX = 2

export function samePlace(a: Place, b: Place): boolean {
  return a.messageId === b.messageId && Math.abs(a.offset - b.offset) <= PLACE_TOLERANCE_PX
}

export interface PlaceRow {
  id: string
  top: number
  bottom: number
}

/** The reading place of a pane spanning `top` to `bottom`, over its server
 *  messages in order. Intersecting, so that a message taller than the pane
 *  still counts. A pane showing only unsent messages falls back to the last
 *  server message above it. */
export function readingPlace(rows: readonly PlaceRow[], top: number, bottom: number): Place | null {
  let inside: PlaceRow | undefined
  let above: PlaceRow | undefined
  for (const row of rows) {
    if (row.bottom > top && row.top < bottom) inside = row
    else if (row.bottom <= top) above = row
  }
  const row = inside ?? above
  return row ? { messageId: row.id, offset: bottom - row.bottom } : null
}

/** How far to scroll so that a message whose bottom edge is at `rowBottom`
 *  sits at `place.offset` from the pane's bottom edge at `paneBottom`. */
export function scrollDelta(rowBottom: number, paneBottom: number, offset: number): number {
  return rowBottom - (paneBottom - offset)
}

/** The point to hold after a jump landed. A jump that did not move the pane
 *  lost no place: what was held is left as it was. A second jump that moved it
 *  keeps the first place, and only the row that draws the control follows. */
export function keepPoint(held: ReturnPoint | null, proposal: Proposal | null, moved: boolean): ReturnPoint | null {
  if (!moved || !proposal) return held
  if (held && held.conversationId === proposal.conversationId) return { ...held, target: proposal.target }
  return { ...proposal }
}

/** What happens to a held point. The reader's own scroll reaching the bottom,
 *  a press, and another conversation being chosen end it. Everything the
 *  thread does itself leaves it: following an arrival, the reader's own send,
 *  a `↓ N NEW` press, a landing that ends at the bottom, a resize that keeps
 *  the bottom. Opening search or the account view and coming back is not a
 *  conversation being chosen. */
export type LifeEvent =
  | 'pressed'
  | 'reader-bottom'
  | 'conversation-chosen'
  | 'followed-arrival'
  | 'own-send'
  | 'new-pill-pressed'
  | 'landed-at-bottom'
  | 'resize-held-bottom'
  | 'view-left-and-back'

const ENDS: ReadonlySet<LifeEvent> = new Set(['pressed', 'reader-bottom', 'conversation-chosen'])

export function lifetime(point: ReturnPoint | null, event: LifeEvent): ReturnPoint | null {
  return ENDS.has(event) ? null : point
}

/** Which way a key scrolls the pane, if it does: End, Page Down, the down
 *  arrow and Space go toward the bottom; their opposites go up. */
export function keyScrolls(key: string, shift: boolean): 'down' | 'up' | null {
  if (key === ' ') return shift ? 'up' : 'down'
  if (key === 'End' || key === 'PageDown' || key === 'ArrowDown') return 'down'
  if (key === 'Home' || key === 'PageUp' || key === 'ArrowUp') return 'up'
  return null
}

/** A scroll event ends the way back only when it is the reader's, the pane is
 *  at the bottom, and it moved down: an upward scroll that starts at the bottom
 *  is still within the bottom's few pixels of slack on its first event. */
export function readerArrived(readers: boolean, atBottom: boolean, from: number, to: number): boolean {
  return readers && atBottom && to > from
}
