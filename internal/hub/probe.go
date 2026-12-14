package hub

// CANT-374 (CANT-375): a new session of a device probes that device's other
// sessions and severs the ones that do not answer.
//
// WHY. A browser's half of a socket can die with no close frame reaching this
// server. The client redials at once, and the dead session stays attached until
// the heartbeat window, holding its person's typing entry and a place in
// fan-out.
//
// WHY A PROBE AND NOT "SUPERSEDE THE DEVICE". Every tab of one browser holds
// one credential and so presents one device id. Closing the older session
// outright would have two live tabs evict each other without end. A live tab
// answers a ping and is left alone.

import (
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/wire"
)

// siblingProbeTimeout is how long a probed session has to answer, and also how
// long a session must have been attached before it is probed at all. R1
// measured a round trip of 8-12 ms (spike/r1-websocket/FINDINGS.md), and a
// background tab still runs message handlers promptly, so 5 s is generous; a
// false sever costs one reconnect.
//
// THE MINIMUM AGE keeps a probe out of a sibling's attach-to-`ready` window. A
// socket that dies and is redialed younger than this is not probed: its ghost
// is left to the heartbeat watchdog.
//
// A variable and not a constant so that tests can shorten it, and an atomic one
// so that writing it cannot race a hub an earlier test left running (CANT-115).
// Nothing in the binary writes it.
var siblingProbeTimeout = func() *atomic.Int64 {
	v := new(atomic.Int64)
	v.Store(int64(5 * time.Second))
	return v
}()

// SetSiblingProbeTimeoutForTest shortens the probe for a test outside this
// package and returns the restore.
func SetSiblingProbeTimeoutForTest(d time.Duration) (restore func()) {
	old := siblingProbeTimeout.Swap(int64(d))
	return func() { siblingProbeTimeout.Store(old) }
}

// probe is one outstanding ping of the server's own. by is the session whose
// attach raised it, for the log lines.
type probe struct {
	id     string
	by     uuid.UUID
	sentAt time.Time
	timer  *time.Timer
}

// stopProbeLocked forgets an outstanding probe. A timer that has already fired
// finds s.probe changed and does nothing. Hub.mu held.
func (s *session) stopProbeLocked() {
	if s.probe != nil {
		s.probe.timer.Stop()
		s.probe = nil
	}
}

// probeSiblings pings every other session of s's device that is old enough and
// is not already being probed.
func (h *Hub) probeSiblings(s *session) {
	timeout := time.Duration(siblingProbeTimeout.Load())
	device := s.conn.DeviceID()

	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.sessions[s.conn.UserID()]
	// s may have been severed by the liveness re-check above, and a session
	// that is not staying has no sibling to replace.
	if _, attached := set[s]; !attached || h.closing {
		return
	}
	now := time.Now()
	for old := range set {
		if old == s || old.conn.DeviceID() != device || old.probe != nil || now.Sub(old.attachedAt) < timeout {
			continue
		}
		p := &probe{id: uuid.NewString(), by: s.conn.SessionID(), sentAt: now}
		// Armed before the enqueue: a full outbox severs inside enqueueLocked,
		// and removeLocked then stops this timer with the session.
		old.probe = p
		p.timer = time.AfterFunc(timeout, func() { h.probeExpired(old, p) })
		h.enqueueLocked(old, wire.Ping{ID: p.id})
	}
}

// pong settles the probe c was answering. An id that matches none is ignored.
func (h *Hub) pong(c Conn, id string) {
	h.mu.Lock()
	s := h.findLocked(c)
	if s == nil || s.probe == nil || s.probe.id != id {
		h.mu.Unlock()
		return
	}
	p := s.probe
	s.stopProbeLocked()
	h.mu.Unlock()
	// INFO, so that production can tell "answered, correctly left alone" from
	// "ghost missed" using INFO lines alone.
	h.logger.Info("sibling probe answered",
		h.attrs(s, "new_session_id", p.by, "rtt_ms", time.Since(p.sentAt).Milliseconds())...)
}

// probeExpired severs a session that did not answer.
//
// OUT OF THE INDEX FIRST, THEN CLOSED, both, which is the package's rule: a
// session left open but unindexed would get no frames and no trigger to catch
// up. Close and not CloseNow, so that a peer that is alive but was too slow
// still receives the code; against a ghost the handshake runs into the
// library's own bounds, and by then the session holds nothing here.
func (h *Hub) probeExpired(s *session, p *probe) {
	h.mu.Lock()
	if s.probe != p || h.closing || !h.removeLocked(s) {
		h.mu.Unlock()
		return
	}
	changed := h.dropTypingLocked(s)
	h.mu.Unlock()

	h.logger.Info("session superseded",
		h.attrs(s, "new_session_id", p.by, "reason", "probe unanswered")...)
	for _, conv := range changed {
		h.emitTyping(conv, nil)
	}
	go func() { _ = s.conn.Close(StatusSuperseded, "superseded") }()
}
