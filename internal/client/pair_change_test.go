package client

// CANT-368 ruling 2: a changed pair ends the wait. pairchange.go is the rule.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/magos/catenary/internal/wire"
)

// --- the scripts the rule must not move --------------------------------------

// The rule only removes waiting, so a run with no rotation sends what it sent
// before the rule existed. Both counts below are literals taken from these two
// scripts run against main, without the rule.

// A refused hour: /ws and /sync answer Catenary's 401, /refresh is black-holed,
// and simulated time stops at exactly one hour.
func TestARefusedHourSendsWhatItSentBefore(t *testing.T) {
	r := newRefusedRig(t, refusedOpts{dead: []string{"/refresh"}})
	r.net.until = r.start.Add(time.Hour)
	stop := r.runTaughtInsideTheHold()
	r.net.freeze(false)
	r.awaitSim(time.Hour)
	// Several polls with the clock stopped, so whatever is due has been sent.
	time.Sleep(40 * r.quantum)
	stop()

	for path, want := range map[string]int{"/ws": 1, "/sync": 11, "/refresh": 11} {
		if got := r.net.count(path); got != want {
			t.Errorf("%d requests to %s over the hour, want the %d main sends", got, path, want)
		}
	}
	if got := r.c.Status().DialsOnPairChange; got != 0 {
		t.Errorf("DialsOnPairChange %d with no rotation, want 0", got)
	}
}

// Eight hours of a dead network, ended on the dial that completes them. The /sync
// count is not asserted: catchUpLoop retries on real time between simulated
// dials, so it varies from run to run on main. What the rule controls is
// asserted in its place.
func TestEightHoursOfADeadNetworkSendsWhatItSentBefore(t *testing.T) {
	const span = 8 * time.Hour
	r := newRig(t, rigOpts{span: span, dead: []string{"/ws", "/sync", "/refresh"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.c.sleep = func(ctx context.Context, d time.Duration) bool {
		if r.net.dialCount() >= int(span/simPerDial) {
			cancel()
			return false
		}
		return sleepFor(ctx, d)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = r.c.Run(ctx) }()
	select {
	case <-done:
	case <-time.After(120 * time.Second):
		r.c.Kill()
		t.Fatalf("only %d dials in the time allowed", r.net.dialCount())
	}

	if got := r.net.dialCount(); got != 5760 {
		t.Errorf("%d requests to /ws over eight hours, want the 5760 main sends", got)
	}
	if got := len(r.net.tape()); got != 1 {
		t.Errorf("%d requests to /refresh over eight hours, want the 1 main sends", got)
	}
	if s := r.c.Status(); s.DialsOnPairChange != 0 || s.SyncsWithheld != 0 {
		t.Errorf("DialsOnPairChange %d and SyncsWithheld %d on a dead network, want 0", s.DialsOnPairChange, s.SyncsWithheld)
	}
}

// --- the rule ------------------------------------------------------------------

// pairRig is a server whose doors a test opens and closes by hand: /ws waits on
// `dial` for what to do with each socket, and /sync refuses what `refuseSync`
// names. /refresh is chain_test.go's family.
type pairRig struct {
	t   *testing.T
	f   *family
	srv *httptest.Server
	clk *fakeClock
	j   *Journal
	c   *Client

	mu         sync.Mutex
	upgrades   []string // the token each upgrade presented
	pages      []string // the token each /sync presented
	refuseSync bool
	deadPath   map[string]bool
	sleeps     []time.Duration // the nominal of every dial backoff, when recorded

	// dial answers one upgrade; nil refuses it with a 503.
	dial func(n int, w http.ResponseWriter, r *http.Request)
}

func newPairRig(t *testing.T, o func(*Config), dial func(n int, w http.ResponseWriter, r *http.Request)) *pairRig {
	t.Helper()
	r := &pairRig{t: t, f: newFamily(t, firstRefresh), clk: newClock(time.Now()), dial: dial, deadPath: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/refresh", func(w http.ResponseWriter, req *http.Request) {
		if r.dead("/refresh") {
			drop(w)
			return
		}
		r.f.serve(w, req)
	})
	mux.HandleFunc("/sync", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.pages = append(r.pages, unpad(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")))
		refuse := r.refuseSync
		r.mu.Unlock()
		if refuse {
			unauthorized(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"log_seq":0,"messages":[],"conversations":[],"users":[],"has_more":false,"server_time":"2026-01-01T00:00:00.000Z"}`))
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.upgrades = append(r.upgrades, unpad(upgradeToken(req.Header.Get("Sec-WebSocket-Protocol"))))
		n, dial := len(r.upgrades)-1, r.dial
		r.mu.Unlock()
		if dial == nil {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		dial(n, w, req)
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	r.j = NewJournal()
	// Ten minutes left: nothing is due until the test moves the clock.
	if err := r.j.Enroll(Credential{
		DeviceID: wire.Uuid(uuid.NewString()), AccessToken: padToken("access-0"),
		AccessExpiresAt: r.clk.now().Add(10 * time.Minute),
		RefreshToken:    firstRefresh, RefreshExpiresAt: r.clk.now().Add(60 * 24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// AN HOUR'S BACKOFF, so a wait that is waited out fails the test.
	cfg := Config{
		BaseURL: r.srv.URL, Journal: r.j, Refresh: true, Now: r.clk.now,
		BackoffMin: time.Hour, BackoffMax: time.Hour,
	}
	if o != nil {
		o(&cfg)
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.c = c
	return r
}

func (r *pairRig) run() {
	done := make(chan struct{})
	go func() { defer close(done); _ = r.c.Run(context.Background()) }()
	r.t.Cleanup(func() { r.c.Kill(); <-done })
}

// rotate makes the pair due and refreshes it, as any explicit caller would.
func (r *pairRig) rotate() {
	r.t.Helper()
	r.clk.add(9*time.Minute + 30*time.Second)
	if err := r.c.RefreshIfDue(context.Background()); err != nil {
		r.t.Fatalf("refresh: %v", err)
	}
}

func (r *pairRig) dead(path string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deadPath[path]
}

func (r *pairRig) set(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

func (r *pairRig) upgraded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.upgrades)
}

func (r *pairRig) paged() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pages)
}

func refuseUpgrade(w http.ResponseWriter) {
	http.Error(w, "down", http.StatusServiceUnavailable)
}

// accept answers the upgrade, reads the hello, and hands the socket to `then`.
func accept(w http.ResponseWriter, req *http.Request, then func(context.Context, *websocket.Conn)) {
	conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{Subprotocols: []string{subprotocolV1}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := context.Background()
	if _, _, err := conn.Read(ctx); err != nil {
		return
	}
	then(ctx, conn)
}

// hold keeps a socket open until the client drops it.
func holdOpen(ctx context.Context, conn *websocket.Conn) {
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
	}
}

func TestASuccessfulRefreshSendsTheNextDialAtOnce(t *testing.T) {
	r := newPairRig(t, nil, func(n int, w http.ResponseWriter, req *http.Request) {
		if n == 0 {
			refuseUpgrade(w)
			return
		}
		accept(w, req, func(ctx context.Context, conn *websocket.Conn) {
			_ = conn.Write(ctx, websocket.MessageText, readyFrame(t))
			holdOpen(ctx, conn)
		})
	})
	r.run()
	awaitFor(t, "the first dial to fail", func() bool { return r.c.Status().DialErrors == 1 })
	r.rotate()
	awaitFor(t, "a session on the new token", func() bool { return r.c.Status().Ready })
	if got, want := r.upgraded(), []string{"access-0", "access-1"}; !slices.Equal(got, want) {
		t.Errorf("upgrades presented %v, want %v", got, want)
	}
	if got := r.c.Status().DialsOnPairChange; got != 1 {
		t.Errorf("DialsOnPairChange %d after one rotation, want 1", got)
	}
}

// The same from CANT-129's refused poll, and the held /sync goes out too.
func TestASuccessfulRefreshEndsTheRefusedPollAtOnce(t *testing.T) {
	r := newPairRig(t, nil, func(_ int, w http.ResponseWriter, req *http.Request) {
		accept(w, req, func(ctx context.Context, conn *websocket.Conn) {
			_ = conn.Write(ctx, websocket.MessageText, readyFrame(t))
			holdOpen(ctx, conn)
		})
	})
	// Catenary refuses the pair and /refresh is down: the token is marked, and
	// the hold is in force on a clock that does not move.
	r.set(func() { r.refuseSync, r.deadPath["/refresh"] = true, true })
	if _, err := r.c.fetch(context.Background(), 0); !errors.Is(err, errUnauthorized) {
		t.Fatalf("the first page = %v, want Catenary's own 401", err)
	}
	r.c.CatchUp()
	r.run()
	awaitFor(t, "both waits to be parked", func() bool {
		s := r.c.Status()
		return s.DialsWithheld >= 1 && s.SyncsWithheld >= 1
	})
	if got := r.upgraded(); len(got) != 0 {
		t.Fatalf("dialed %v with a refused token", got)
	}
	r.set(func() { r.refuseSync, r.deadPath["/refresh"] = false, false })
	r.rotate()
	defer func() {
		if t.Failed() {
			t.Logf("status %+v upgrades %v pages %v held %q", r.c.Status(), r.upgraded(), r.paged(), unpad(r.c.credential().AccessToken))
		}
	}()
	awaitFor(t, "a session and a page on the new token", func() bool {
		s := r.c.Status()
		return s.Ready && s.CaughtUp
	})
	tok := unpad(r.c.credential().AccessToken)
	if got := r.upgraded(); !slices.Equal(got, []string{tok}) {
		t.Errorf("upgrades presented %v, want only %q", got, tok)
	}
	if got := r.paged(); got[len(got)-1] != tok {
		t.Errorf("pages presented %v, want the held one to go out with %q", got, tok)
	}
	if got := r.c.Status().DialsOnPairChange; got != 1 {
		t.Errorf("DialsOnPairChange %d after one rotation, want 1: the dial wait and not the /sync's", got)
	}
}

// A refresh that completes while the old-token dial is still in flight leaves no
// wait after that dial fails, including when a /sync has already gone out with
// the new token.
func TestARotationDuringTheDialLeavesNoWaitAfterIt(t *testing.T) {
	release := make(chan struct{})
	r := newPairRig(t, nil, func(n int, w http.ResponseWriter, req *http.Request) {
		if n == 0 {
			<-release
			refuseUpgrade(w)
			return
		}
		accept(w, req, func(ctx context.Context, conn *websocket.Conn) {
			_ = conn.Write(ctx, websocket.MessageText, readyFrame(t))
			holdOpen(ctx, conn)
		})
	})
	r.run()
	awaitFor(t, "the first dial to be in flight", func() bool { return len(r.upgraded()) == 1 })
	r.rotate()
	r.c.CatchUp()
	awaitFor(t, "a /sync with the new token", func() bool { return slices.Contains(r.paged(), "access-1") })
	close(release)
	awaitFor(t, "a session on the new token", func() bool { return r.c.Status().Ready })
	if got, want := r.upgraded(), []string{"access-0", "access-1"}; !slices.Equal(got, want) {
		t.Errorf("upgrades presented %v, want %v", got, want)
	}
	if got := r.c.Status().DialsOnPairChange; got != 1 {
		t.Errorf("DialsOnPairChange %d after one rotation, want 1", got)
	}
}

// A session that opened and whose pair rotated while it was up still waits its
// jittered backoff when it ends, however it ends. And the rotation itself opens
// no dial while the socket is up.
func TestAnOpenedSessionKeepsItsBackoffAfterARotation(t *testing.T) {
	internal := func(ctx context.Context, conn *websocket.Conn) {
		_ = conn.Write(ctx, websocket.MessageText, readyFrame(t))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"error","code":"internal","message":"x","retryable":true}`))
		_ = conn.Close(websocket.StatusPolicyViolation, "")
	}
	for _, tc := range []struct {
		name string
		up   func(context.Context, *websocket.Conn) // before the test says to end
		end  func(context.Context, *websocket.Conn)
	}{
		{"after ready", func(ctx context.Context, conn *websocket.Conn) {
			_ = conn.Write(ctx, websocket.MessageText, readyFrame(t))
		}, func(context.Context, *websocket.Conn) {}},
		{"without reaching ready", func(context.Context, *websocket.Conn) {}, func(context.Context, *websocket.Conn) {}},
		{"with error{internal}", func(context.Context, *websocket.Conn) {}, internal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := make(chan struct{})
			r := newPairRig(t, nil, func(_ int, w http.ResponseWriter, req *http.Request) {
				accept(w, req, func(ctx context.Context, conn *websocket.Conn) {
					tc.up(ctx, conn)
					<-end
					tc.end(ctx, conn)
				})
			})
			var cut atomic.Bool
			waited := make(chan time.Duration, 1)
			r.c.sleep = func(ctx context.Context, d time.Duration) bool {
				waited <- d
				select {
				case <-ctx.Done():
					cut.Store(true)
				case <-time.After(100 * time.Millisecond):
				}
				<-ctx.Done() // park: one wait is all this looks at
				return false
			}
			r.run()
			awaitFor(t, "the socket", func() bool { return r.c.Status().Connected })
			r.rotate()
			time.Sleep(50 * time.Millisecond)
			if got := r.upgraded(); len(got) != 1 {
				t.Errorf("a rotation with the socket up dialed: %v", got)
			}
			close(end)
			select {
			case d := <-waited:
				if d < 48*time.Minute || d > time.Hour {
					t.Errorf("waited %s after the session, want the jittered hour", d)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no backoff was waited")
			}
			time.Sleep(200 * time.Millisecond)
			if cut.Load() {
				t.Error("the backoff after an opened session was ended early")
			}
			if got := r.c.Status().DialsOnPairChange; got != 0 {
				t.Errorf("DialsOnPairChange %d, want 0", got)
			}
		})
	}
}

// Opened with A, rotated to B while up, B refused and its refresh held, socket
// dropped: the client polls the refused wait once per dial interval. A rule that
// compared against the last dial's A would end every poll and spin.
func TestARefusedPollAfterARotatedSessionDoesNotSpin(t *testing.T) {
	const interval = 20 * time.Millisecond
	end := make(chan struct{})
	r := newPairRig(t, func(cfg *Config) { cfg.BackoffMin, cfg.BackoffMax = interval, interval },
		func(_ int, w http.ResponseWriter, req *http.Request) {
			accept(w, req, func(ctx context.Context, conn *websocket.Conn) {
				_ = conn.Write(ctx, websocket.MessageText, readyFrame(t))
				<-end
			})
		})
	r.run()
	awaitFor(t, "the session", func() bool { return r.c.Status().Ready })
	r.rotate()
	r.set(func() { r.refuseSync, r.deadPath["/refresh"] = true, true })
	r.c.CatchUp()
	awaitFor(t, "B refused and its refresh held", func() bool {
		s := r.c.Status()
		return s.TokenRefused && s.ChainLength == 1
	})
	close(end)
	awaitFor(t, "the refused dial poll", func() bool { return r.c.Status().DialsWithheld >= 1 })
	start, before := time.Now(), r.c.Status().DialsWithheld
	time.Sleep(60 * interval)
	rose := r.c.Status().DialsWithheld - before
	if most := int(time.Since(start)/interval) + 1; rose > most {
		t.Errorf("dialsWithheld rose by %d in %d dial intervals", rose, most)
	}
	if got := r.upgraded(); len(got) != 1 {
		t.Errorf("upgrades presented %v, want only the session's", got)
	}
	if got := r.c.Status().DialsOnPairChange; got != 0 {
		t.Errorf("DialsOnPairChange %d, want 0", got)
	}
}

// A terminal client sends nothing when the pair changes under it.
func TestAChangedPairSendsNothingInATerminalState(t *testing.T) {
	r := newPairRig(t, nil, func(_ int, w http.ResponseWriter, req *http.Request) {
		accept(w, req, func(ctx context.Context, conn *websocket.Conn) {
			_ = conn.Close(4001, "revoked")
		})
	})
	r.run()
	awaitFor(t, "the terminal", func() bool { return r.c.Status().Terminal.Kind != NotTerminal })
	time.Sleep(50 * time.Millisecond)
	dials, pages := r.upgraded(), r.paged()
	r.rotate()
	time.Sleep(100 * time.Millisecond)
	if got := r.upgraded(); !slices.Equal(got, dials) {
		t.Errorf("upgrades %v after the rotation, were %v", got, dials)
	}
	if got := r.paged(); !slices.Equal(got, pages) {
		t.Errorf("pages %v after the rotation, were %v", got, pages)
	}
}

// The ramp is not reset: the wait after a dial the rule sent early is the one
// that would have followed any failed dial.
func TestADialSentEarlyAdvancesTheRamp(t *testing.T) {
	r := newPairRig(t, func(cfg *Config) {
		cfg.BackoffMin, cfg.BackoffMax = time.Second, time.Hour
		cfg.Faults.NoJitter = true
	}, nil)
	r.c.sleep = func(ctx context.Context, d time.Duration) bool {
		r.set(func() { r.sleeps = append(r.sleeps, d) })
		r.mu.Lock()
		n := len(r.sleeps)
		r.mu.Unlock()
		switch n {
		case 1:
			return true // waited out
		case 2:
			r.rotate() // and the rule ends this one
			<-ctx.Done()
			return false
		}
		r.c.Kill()
		return false
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = r.c.Run(context.Background()) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		r.c.Kill()
		t.Fatal("the third wait never happened")
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(r.sleeps, want) {
		t.Errorf("waits %v, want %v", r.sleeps, want)
	}
	if got := r.c.Status().DialsOnPairChange; got != 1 {
		t.Errorf("DialsOnPairChange %d, want 1", got)
	}
}
