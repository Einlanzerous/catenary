package client

// CANT-407: a socket that opens and never gets `ready` is given up on. The
// heartbeat starts at `ready`, so before this nothing ever replaced it.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// preReadyServer accepts every upgrade, reads the hello and hands the socket to
// serve; then it holds the socket until the client drops it. dials counts the
// upgrades, dropped the sockets the client ended.
func preReadyServer(t *testing.T, serve func(conn *websocket.Conn)) (url string, dials, dropped *atomic.Int64) {
	t.Helper()
	dials, dropped = new(atomic.Int64), new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" {
			http.Error(w, "no /sync here", http.StatusServiceUnavailable)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{subprotocolV1}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		dials.Add(1)
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		serve(conn)
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				dropped.Add(1)
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, dials, dropped
}

func runClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	cfg.Journal = enrolledJournal(t, "token")
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = c.Run(context.Background())
	}()
	t.Cleanup(func() {
		c.Kill()
		<-done
	})
	return c
}

func TestASocketSilentBeforeReadyIsSevered(t *testing.T) {
	url, dials, dropped := preReadyServer(t, func(*websocket.Conn) {})
	c := runClient(t, Config{BaseURL: url, ReadyTimeout: 100 * time.Millisecond, BackoffMin: 10 * time.Millisecond})

	awaitFor(t, "the silent socket to be dropped and redialed", func() bool {
		return dropped.Load() >= 1 && dials.Load() >= 2
	})
	s := c.Status()
	if s.Terminal.Kind != NotTerminal || s.HeartbeatSevers != 0 || s.Readys != 0 {
		t.Errorf("terminal %v, heartbeat severs %d, readys %d; want a plain reconnect",
			s.Terminal.Kind, s.HeartbeatSevers, s.Readys)
	}
}

// Each frame restarts the deadline, and `ready` ends it: the socket outlives
// several deadlines' worth of replay and then of quiet.
func TestFramesBeforeReadyRestartTheDeadlineAndReadyEndsIt(t *testing.T) {
	const quiet = 500 * time.Millisecond
	ready := readyFrame(t)
	url, dials, dropped := preReadyServer(t, func(conn *websocket.Conn) {
		ctx := context.Background()
		for range 8 {
			time.Sleep(quiet / 5)
			if conn.Write(ctx, websocket.MessageText, []byte(`{"type":"something_new"}`)) != nil {
				return
			}
		}
		_ = conn.Write(ctx, websocket.MessageText, ready)
	})
	c := runClient(t, Config{BaseURL: url, ReadyTimeout: quiet})

	awaitFor(t, "ready", func() bool { return c.Status().Ready })
	time.Sleep(2 * quiet)
	if s := c.Status(); !s.Ready || dials.Load() != 1 || dropped.Load() != 0 {
		t.Errorf("ready %v, dials %d, dropped %d; want the first socket still up", s.Ready, dials.Load(), dropped.Load())
	}
}
