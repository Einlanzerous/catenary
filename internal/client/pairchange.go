package client

// CANT-368 ruling 2: a changed pair ends the wait.
//
// CANT-31's record §5 (docs/decisions/cant-31-refresh-and-terminal-reconnect.md);
// its TS twin is web/src/transport/pairchange.ts and its Dart twin is
// dart-client/lib/src/pairchange.dart. Where this file and the record disagree,
// fix the record first and then all three.
//
// THE RULE. Each wait carries the one token it is waiting to get rid of, and only
// two kinds of wait carry one: the backoff after a dial that never opened a
// socket carries the token that dial presented, and CANT-129's refused poll (the
// dial's, and the catch-up loop's) carries the token marked refused. A pending
// wait is ended, or not started, when no socket is open, the wait carries a
// token, and the held access token is a different one.
//
// IT ENDS A WAIT AND NOTHING ELSE. The loop goes round through every gate as it
// did before, the ramp is not reset, and no request is added. The wait after a
// session that opened carries no token, so it keeps its jitter whether or not the
// pair rotated while the socket was up.

import "context"

// waitEnds is the rule, pure. CANT-156's shared vectors hold the three
// implementations to the same answers.
func waitEnds(socketOpen bool, waiting, held string) bool {
	return !socketOpen && waiting != "" && held != waiting
}

// pairWait is one wait the rule may end: the token it is waiting to get rid of,
// and how to end it.
type pairWait struct {
	waiting string
	cancel  context.CancelFunc
	ended   bool
}

// endsWait asks the rule about a wait carrying `waiting`, now. The held token is
// re-read from the Journal, so another context's rotation counts.
func (c *Client) endsWait(waiting string) bool {
	held := c.credential().AccessToken
	c.mu.Lock()
	open := c.conn != nil
	c.mu.Unlock()
	return waitEnds(open, waiting, held)
}

// noteRotation is this context learning of a rotation: its own, or one it finds
// under the lock. It ends every pending wait the rule says to end.
//
// EVERY WAIT IS JUDGED HERE, TOGETHER, BEFORE ANY OF THEM RESUMES. The dial's
// poll and the catch-up's wait for the same pair; judged each in its own
// goroutine, the dial could open its socket first and leave the catch-up
// reading "a socket is open" and sleeping on.
func (c *Client) noteRotation() {
	held := c.credential().AccessToken
	c.mu.Lock()
	defer c.mu.Unlock()
	for w := range c.pairWaits {
		if waitEnds(c.conn != nil, w.waiting, held) {
			w.ended = true
			w.cancel()
			delete(c.pairWaits, w)
		}
	}
}

// unlessPairChanges runs wait, which carries the token `waiting` ("" for none),
// and reports whether the rule skipped it or ended it early by cancelling the
// context it was given.
func (c *Client) unlessPairChanges(ctx context.Context, waiting string, wait func(context.Context)) (ended bool) {
	if waiting == "" {
		wait(ctx)
		return false
	}
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &pairWait{waiting: waiting, cancel: cancel}
	// REGISTERED BEFORE THE ENTRY CHECK, so a rotation between the two is not
	// lost.
	c.mu.Lock()
	c.pairWaits[w] = struct{}{}
	c.mu.Unlock()
	skip := c.endsWait(waiting)
	if !skip {
		wait(wctx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pairWaits, w)
	return skip || w.ended
}
