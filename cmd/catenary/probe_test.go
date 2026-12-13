package main

// CANT-375, end to end: the router setup() builds, the real hub and real
// sockets. Two sockets opened with one enrollment are one device, which is what
// two tabs of one browser are.

import (
	"log/slog"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/magos/catenary/internal/hub"
	"github.com/magos/catenary/internal/wire"
)

const testProbeTimeout = 500 * time.Millisecond

func (s *session) ping() wire.Ping {
	s.t.Helper()
	f := s.next()
	p, ok := f.(wire.Ping)
	if !ok {
		s.t.Fatalf("next frame = %T %+v, want the sibling probe's ping", f, f)
	}
	return p
}

// wait polls for a log record, which the server writes on its own goroutine.
func (r *recorder) wait(t *testing.T, msg string, match func(slog.Record) bool) slog.Record {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, rec := range r.find(msg) {
			if match == nil || match(rec) {
				return rec
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q line", msg)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestASecondSessionOfADeviceProbesTheFirst(t *testing.T) {
	t.Cleanup(hub.SetSiblingProbeTimeoutForTest(testProbeTimeout))
	r := newRig(t)
	ada := mkUser(r.ctx, t, r.pool, "ada", "Ada")

	t.Run("an answered probe leaves it open", func(t *testing.T) {
		device := r.enroll(ada, "laptop")
		first := openAt(t, r.ctx, r.base, device, ada)
		time.Sleep(testProbeTimeout + 100*time.Millisecond)
		openAt(t, r.ctx, r.base, device, ada)

		first.send(wire.Pong{ID: first.ping().ID})
		rec := r.log.wait(t, "sibling probe answered", nil)
		if rec.Level != slog.LevelInfo {
			t.Errorf("level = %v, want INFO", rec.Level)
		}
		time.Sleep(2 * testProbeTimeout)
		first.pingPong()
		if got := r.log.find("session superseded"); len(got) != 0 {
			t.Errorf("superseded lines = %d, want none", len(got))
		}
	})

	t.Run("an unanswered probe closes it 4003", func(t *testing.T) {
		device := r.enroll(ada, "phone")
		first := openAt(t, r.ctx, r.base, device, ada)
		time.Sleep(testProbeTimeout + 100*time.Millisecond)
		second := openAt(t, r.ctx, r.base, device, ada)

		first.ping()
		if code := first.expectClose(); code != websocket.StatusCode(4003) {
			t.Errorf("close = %d, want 4003", code)
		}
		if rec := r.log.wait(t, "session superseded", nil); rec.Level != slog.LevelInfo {
			t.Errorf("level = %v, want INFO", rec.Level)
		}
		closed := r.log.wait(t, "session closed", func(rec slog.Record) bool {
			return attrOf(rec, "reason") == "superseded"
		})
		if got := attrOf(closed, "status"); got != int64(4003) {
			t.Errorf("status = %v, want 4003", got)
		}
		for _, rec := range r.log.find("session closed") {
			if attrOf(rec, "reason") == "heartbeat timeout" {
				t.Error("a superseded session was logged as a heartbeat timeout")
			}
		}
		second.pingPong()
	})
}
