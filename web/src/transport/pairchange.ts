/* A changed pair ends the wait — mirrors internal/client/pairchange.go
 * (CANT-368 ruling 2).
 *
 * CANT-31's record §5 (docs/decisions/cant-31-refresh-and-terminal-reconnect.md).
 * Where this file and the record disagree, fix the record first.
 *
 * PURE. Which token a wait carries, and when the question is asked, are the
 * transport's.
 */

/** What `waitEnds` decides over. */
export interface WaitInput {
  /** A socket is open. */
  socketOpen: boolean
  /** The one token the wait is waiting to get rid of, or null for a wait that
   *  carries none. */
  waitingToken: string | null
  /** The access token the pair would present now. */
  heldToken: string
}

/** Whether to end a dial or catch-up wait, or not to start it: no socket is
 *  open, the wait carries a token, and the held token is a different one. */
export function waitEnds({ socketOpen, waitingToken, heldToken }: WaitInput): boolean {
  return !socketOpen && waitingToken !== null && heldToken !== waitingToken
}
