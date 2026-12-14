package hub

// CANT-375: the sibling probe, against the in-memory peer.

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/wire"
)

func probeTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	t.Cleanup(SetSiblingProbeTimeoutForTest(d))
}

// attachDevice is attach for a session of a named device: two tabs of one
// browser are one device.
func (f *fixture) attachDevice(user, device uuid.UUID) *peer {
	p := newPeer(user)
	p.device = device
	detach := f.hub.Attach(p)
	p.mu.Lock()
	p.detach = detach
	p.mu.Unlock()
	return p
}

// age makes every attached session old enough to be probed, without waiting.
func (f *fixture) age() {
	f.hub.mu.Lock()
	defer f.hub.mu.Unlock()
	for _, set := range f.hub.sessions {
		for s := range set {
			s.attachedAt = time.Now().Add(-24 * time.Hour)
		}
	}
}

func asPing(t *testing.T, fr wire.ServerFrame) wire.Ping {
	t.Helper()
	p, ok := fr.(wire.Ping)
	if !ok {
		t.Fatalf("frame = %T %+v, want ping", fr, fr)
	}
	return p
}

// deaf makes the peer's Close end nothing: a ghost's read loop does not return
// when it is asked to close.
func deaf(p *peer) {
	p.mu.Lock()
	p.detach = nil
	p.mu.Unlock()
}

func (r *recorder) named(msg string) []slog.Record {
	var out []slog.Record
	for _, rec := range r.atLeast(slog.LevelDebug) {
		if rec.Message == msg {
			out = append(out, rec)
		}
	}
	return out
}

func TestSiblingsThatAnswerTheProbeAreLeftAlone(t *testing.T) {
	const timeout = 300 * time.Millisecond
	probeTimeout(t, timeout)
	f := newFixture(t)
	device := uuid.New()
	a, b := f.attachDevice(f.ada, device), f.attachDevice(f.ada, device)
	f.age()
	c := f.attachDevice(f.ada, device)

	for _, p := range []*peer{a, b} {
		ping := asPing(t, p.next(t))
		f.hub.Handle(context.Background(), p, wire.Pong{ID: ping.ID})
	}
	time.Sleep(2 * timeout)

	if n := f.hub.Attached(); n != 3 {
		t.Errorf("attached = %d, want all 3", n)
	}
	for _, p := range []*peer{a, b, c} {
		if got := p.closedWith(); len(got) != 0 {
			t.Errorf("a live session was closed with %v", got)
		}
	}
	c.nothing(t)
	answered := f.log.named("sibling probe answered")
	if len(answered) != 2 {
		t.Fatalf("answered lines = %d, want 2", len(answered))
	}
	for _, rec := range answered {
		if rec.Level != slog.LevelInfo {
			t.Errorf("level = %v, want INFO", rec.Level)
		}
		if got := f.log.attr(rec, "new_session_id"); got != c.id {
			t.Errorf("new_session_id = %v, want %v", got, c.id)
		}
		if f.log.attr(rec, "rtt_ms") == nil {
			t.Error("no rtt_ms")
		}
	}
}

// The ghost: a socket whose client has gone answers nothing, and its Close
// returns without its read loop ending. The sever itself takes it out of the
// hub and clears its typing.
func TestASilentSiblingIsSeveredAndItsTypingClears(t *testing.T) {
	probeTimeout(t, 100*time.Millisecond)
	f := newFixture(t)
	device := uuid.New()
	ghost := f.attachDevice(f.ada, device)
	deaf(ghost)
	theo := f.attach(f.theo)
	f.hub.Handle(context.Background(), ghost, wire.ClientTyping{
		ConversationID: wire.Uuid(f.conv.String()), State: wire.TypingStateStart})
	if ty, ok := theo.next(t).(wire.ServerTyping); !ok || len(ty.UserIds) != 1 {
		t.Fatalf("theo did not see ada typing: %+v", ty)
	}
	f.age()
	fresh := f.attachDevice(f.ada, device)

	if ty, ok := theo.next(t).(wire.ServerTyping); !ok || len(ty.UserIds) != 0 {
		t.Fatalf("theo's next frame = %+v, want an empty typing list", ty)
	}
	// Exactly StatusSuperseded, which is 4003 and no other code.
	waitClosed(t, ghost, 4003)
	if StatusSuperseded != 4003 {
		t.Errorf("StatusSuperseded = %d, want 4003", StatusSuperseded)
	}
	if got := ghost.closedFor(); got != "superseded" {
		t.Errorf("reason = %q, want superseded", got)
	}
	if n := f.hub.Attached(); n != 2 {
		t.Errorf("attached = %d, want theo and the new session", n)
	}
	stillOpen(t, fresh)

	lines := f.log.named("session superseded")
	if len(lines) != 1 {
		t.Fatalf("superseded lines = %d, want 1", len(lines))
	}
	rec := lines[0]
	if rec.Level != slog.LevelInfo {
		t.Errorf("level = %v, want INFO", rec.Level)
	}
	for key, want := range map[string]any{
		"session_id": ghost.id, "new_session_id": fresh.id, "device_id": device, "reason": "probe unanswered",
	} {
		if got := f.log.attr(rec, key); got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestAProbeReachesOnlyAnOlderSiblingOfTheSameDeviceAndOnlyOnce(t *testing.T) {
	probeTimeout(t, time.Hour)
	f := newFixture(t)
	device := uuid.New()
	old := f.attachDevice(f.ada, device)
	otherDevice := f.attachDevice(f.ada, uuid.New())
	otherUser := f.attachDevice(f.theo, device)
	f.age()

	young := f.attachDevice(f.ada, device)
	asPing(t, old.next(t))
	// `young` is too young to be probed, and `old` already has a probe out.
	newest := f.attachDevice(f.ada, device)

	for _, p := range []*peer{old, otherDevice, otherUser, young, newest} {
		p.nothing(t)
	}
}

func TestAPongThatMatchesNoProbeSettlesNothing(t *testing.T) {
	probeTimeout(t, 100*time.Millisecond)
	f := newFixture(t)
	device := uuid.New()
	ghost := f.attachDevice(f.ada, device)
	f.age()
	f.attachDevice(f.ada, device)
	asPing(t, ghost.next(t))
	f.hub.Handle(context.Background(), ghost, wire.Pong{ID: "somebody else's"})
	waitClosed(t, ghost, StatusSuperseded)
}

func TestAnOutstandingProbeDiesWithItsSession(t *testing.T) {
	const timeout = 100 * time.Millisecond

	t.Run("detach", func(t *testing.T) {
		probeTimeout(t, timeout)
		f := newFixture(t)
		device := uuid.New()
		ghost := f.attachDevice(f.ada, device)
		f.age()
		f.attachDevice(f.ada, device)
		asPing(t, ghost.next(t))
		ghost.detach()
		time.Sleep(3 * timeout)
		if got := ghost.closedWith(); len(got) != 0 {
			t.Errorf("a detached session was closed with %v", got)
		}
	})

	t.Run("shutdown", func(t *testing.T) {
		probeTimeout(t, timeout)
		f := newFixture(t)
		device := uuid.New()
		ghost := f.attachDevice(f.ada, device)
		deaf(ghost)
		f.age()
		f.attachDevice(f.ada, device)
		asPing(t, ghost.next(t))
		ctx, cancel := context.WithTimeout(context.Background(), 3*timeout)
		defer cancel()
		_ = f.hub.Shutdown(ctx)
		if got := ghost.closedWith(); len(got) != 1 || got[0] != 1001 {
			t.Errorf("closed with %v, want the drain's 1001 alone", got)
		}
	})
}
