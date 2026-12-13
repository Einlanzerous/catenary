package api

// CANT-22 — the door, without a database.
//
// Every seam the socket needs is a function on Deps, so this file can stand
// the whole upgrade, handshake and frame loop up against stubs and drive it
// over a REAL socket: httptest.Server on one end, coder/websocket's Dial on the
// other. What it cannot claim is that the stubs are the store's real answers;
// cmd/catenary/socket_test.go makes that claim through setup() and Postgres.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
	"github.com/magos/catenary/internal/wireview"
)

const testHead = int64(4120)

// stubs is one caller, one token, and a channel per seam so a test can read
// what the door handed the store.
type stubs struct {
	token  string
	caller store.Caller

	hellos   chan store.HelloRequest
	sends    chan store.NewMessage
	sent     store.Sent
	sendErr  error
	attached chan *Session
	detached chan *Session
	handled  chan wire.ClientFrame

	// onAttach, when set, runs inside Attach with the session, before Attach
	// returns to the door. A test that needs to act while the door is still
	// between the binding and `ready` acts here.
	onAttach func(*Session)
}

func newStubs(t *testing.T) *stubs {
	t.Helper()
	tok, _, err := store.MintToken()
	if err != nil {
		t.Fatal(err)
	}
	return &stubs{
		token:    tok,
		caller:   store.Caller{UserID: uuid.New(), DeviceID: uuid.New(), Kind: "person"},
		hellos:   make(chan store.HelloRequest, 8),
		sends:    make(chan store.NewMessage, 8),
		attached: make(chan *Session, 8),
		detached: make(chan *Session, 8),
		handled:  make(chan wire.ClientFrame, 8),
	}
}

func (s *stubs) deps() Deps {
	return Deps{
		Logger: discardLogger(),
		Authenticate: func(_ context.Context, token string) (store.Caller, error) {
			if token != s.token {
				return store.Caller{}, store.ErrUnauthorized
			}
			return s.caller, nil
		},
		Hello: func(_ context.Context, req store.HelloRequest) (store.HelloResult, error) {
			s.hellos <- req
			return store.HelloResult{Outcome: store.HelloBehind, Head: testHead, Cursor: req.Cursor}, nil
		},
		Send: func(_ context.Context, m store.NewMessage) (store.Sent, error) {
			s.sends <- m
			if s.sendErr != nil {
				return store.Sent{}, s.sendErr
			}
			return s.sent, nil
		},
		Attach: func(sess *Session) func() {
			s.attached <- sess
			if s.onAttach != nil {
				s.onAttach(sess)
			}
			return func() { s.detached <- sess }
		},
		Handle: func(_ context.Context, _ *Session, f wire.ClientFrame) { s.handled <- f },
	}
}

func serve(t *testing.T, d Deps) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(NewRouter(d))
	t.Cleanup(srv.Close)
	return srv
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// dial opens the socket with the given subprotocols. A non-101 comes back as
// an error with the response attached, body included.
func dial(t *testing.T, srv *httptest.Server, protos ...string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	conn, resp, err := websocket.Dial(testCtx(t), "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws",
		&websocket.DialOptions{Subprotocols: protos})
	if conn != nil {
		t.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, resp, err
}

func tokenProto(token string) string { return tokenSubprotocolPrefix + token }

func refusalBody(t *testing.T, resp *http.Response) map[string]string {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("refusal body %q is not JSON: %v", raw, err)
	}
	return body
}

func sendText(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	var b []byte
	switch x := v.(type) {
	case string:
		b = []byte(x)
	default:
		var err error
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Write(testCtx(t), websocket.MessageText, b); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func readServer(t *testing.T, conn *websocket.Conn) wire.ServerFrame {
	t.Helper()
	_, data, err := conn.Read(testCtx(t))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	f, err := wire.DecodeServerFrame(data)
	if err != nil {
		t.Fatalf("server sent a frame the generated decoder refuses: %v\n%s", err, data)
	}
	if f == nil {
		t.Fatalf("server sent a frame of unknown type: %s", data)
	}
	return f
}

// expectClose reads until the connection closes and asserts the status.
func expectClose(t *testing.T, conn *websocket.Conn, want websocket.StatusCode) string {
	t.Helper()
	_, data, err := conn.Read(testCtx(t))
	if err == nil {
		t.Fatalf("expected the socket to close, got a frame: %s", data)
	}
	var ce websocket.CloseError
	if !errors.As(err, &ce) {
		t.Fatalf("expected a close, got: %v", err)
	}
	if ce.Code != want {
		t.Errorf("close status = %d (%s), want %d", ce.Code, ce.Reason, want)
	}
	return ce.Reason
}

// readServerWithin and expectCloseWithin are readServer and expectClose with
// a caller-chosen bound instead of testCtx's fixed 5 s — the heartbeat tests
// below wait out a real window, which is longer than that.
func readServerWithin(t *testing.T, conn *websocket.Conn, d time.Duration) wire.ServerFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	f, err := wire.DecodeServerFrame(data)
	if err != nil {
		t.Fatalf("server sent a frame the generated decoder refuses: %v\n%s", err, data)
	}
	if f == nil {
		t.Fatalf("server sent a frame of unknown type: %s", data)
	}
	return f
}

func expectCloseWithin(t *testing.T, conn *websocket.Conn, want websocket.StatusCode, d time.Duration) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err == nil {
		t.Fatalf("expected the socket to close, got a frame: %s", data)
	}
	var ce websocket.CloseError
	if !errors.As(err, &ce) {
		t.Fatalf("expected a close, got: %v", err)
	}
	if ce.Code != want {
		t.Errorf("close status = %d (%s), want %d", ce.Code, ce.Reason, want)
	}
	return ce.Reason
}

func helloFor(s *stubs, cursor *int64) wire.ClientHello {
	info := "catenary-test/0"
	return wire.ClientHello{
		WireVersion:      wire.WireVersion,
		DeviceID:         wire.Uuid(s.caller.DeviceID.String()),
		ResumeFromLogSeq: cursor,
		ClientInfo:       &info,
	}
}

// open is the happy path up to and including `ready`.
func open(t *testing.T, srv *httptest.Server, s *stubs) (*websocket.Conn, wire.ServerReady) {
	t.Helper()
	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	cursor := int64(41207)
	sendText(t, conn, helloFor(s, &cursor))
	ready, ok := readServer(t, conn).(wire.ServerReady)
	if !ok {
		t.Fatalf("first server frame was not ready")
	}
	return conn, ready
}

// --- the upgrade -----------------------------------------------------------

func TestUpgradeRefusesWithoutACredential(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	for name, protos := range map[string][]string{
		"only catenary.v1 offered": {subprotocolV1},
		"no subprotocol at all":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			_, resp, err := dial(t, srv, protos...)
			if err == nil {
				t.Fatal("an unauthenticated upgrade was accepted")
			}
			if resp == nil || resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %v, want 401", resp)
			}
			// THE SAME BODY GET /sync WRITES. One way to say no.
			if body := refusalBody(t, resp); body["code"] != "unauthorized" {
				t.Errorf("refusal body = %v", body)
			}
		})
	}
}

func TestUpgradeRefusesAnUnknownCredential(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	other, _, err := store.MintToken()
	if err != nil {
		t.Fatal(err)
	}
	_, resp, err := dial(t, srv, subprotocolV1, tokenProto(other))
	if err == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("well-formed unknown token: err=%v status=%v, want 401", err, resp)
	}
	if body := refusalBody(t, resp); body["code"] != "unauthorized" {
		t.Errorf("refusal body = %v", body)
	}
}

// A malformed request is a 400 and says nothing about credentials — the same
// rule POST /enroll follows.
func TestUpgradeRefusesAMalformedOffer(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	for name, protos := range map[string][]string{
		"token not shaped like one": {subprotocolV1, tokenProto("not-a-token")},
		"token with padding":        {subprotocolV1, tokenProto(s.token[:42] + "=")},
		"two tokens":                {subprotocolV1, tokenProto(s.token), tokenProto(s.token)},
		"catenary.v1 not offered":   {tokenProto(s.token)},
	} {
		t.Run(name, func(t *testing.T) {
			_, resp, err := dial(t, srv, protos...)
			if err == nil {
				t.Fatal("a malformed offer was accepted")
			}
			if resp == nil || resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %v, want 400", resp)
			}
			if body := refusalBody(t, resp); body["error"] == "" || body["code"] != "" {
				t.Errorf("a 400 carries an error and no code: %v", body)
			}
		})
	}
}

func TestUpgradeRefusesABot(t *testing.T) {
	s := newStubs(t)
	s.caller = store.Caller{UserID: uuid.New(), Kind: "bot"}
	srv := serve(t, s.deps())

	_, resp, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a bot's upgrade: err=%v status=%v, want 401 — a bot has no device to bind", err, resp)
	}
}

// CANT-28: two values offered, ONE echoed. The credential must not appear in
// any response header on the 101, because proxies log those.
func TestTheTokenIsNotEchoed(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	_, resp, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if got := resp.Header.Values("Sec-WebSocket-Protocol"); len(got) != 1 || got[0] != subprotocolV1 {
		t.Errorf("Sec-WebSocket-Protocol on the 101 = %q, want exactly [%q]", got, subprotocolV1)
	}
	for name, values := range resp.Header {
		for _, v := range values {
			if strings.Contains(v, s.token) {
				t.Errorf("the token is echoed in response header %s", name)
			}
		}
	}
}

func TestTheRouteIsAbsentWithoutAllThreeSeams(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	d.Send = nil
	h := NewRouter(d)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /ws with Send unwired = %d, want 404: a half-wired socket is worse than none", rec.Code)
	}
}

// --- the handshake ---------------------------------------------------------

func TestHelloBindsTheSocketToTheAccountAndDevice(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	conn, ready := open(t, srv, s)
	defer conn.CloseNow()

	if ready.Resumed {
		t.Error("ready.resumed = true; the server never sets it in wire version 1 (CANT-24 ruling 0)")
	}
	if ready.LogSeq != testHead {
		t.Errorf("ready.log_seq = %d, want head %d", ready.LogSeq, testHead)
	}
	if ready.WireVersion == nil || *ready.WireVersion != wire.WireVersion {
		t.Errorf("ready.wire_version = %v, want %d", ready.WireVersion, wire.WireVersion)
	}
	if ready.HeartbeatIntervalSec != DefaultHeartbeatIntervalSec || ready.MissedPongLimit != DefaultMissedPongLimit {
		t.Errorf("ready announces %d s / %d, want %d s / %d",
			ready.HeartbeatIntervalSec, ready.MissedPongLimit, DefaultHeartbeatIntervalSec, DefaultMissedPongLimit)
	}
	if _, err := time.Parse(wireview.TimeLayout, string(ready.ServerTime)); err != nil {
		t.Errorf("ready.server_time %q is not the wire format: %v", ready.ServerTime, err)
	}
	sessionID, err := uuid.Parse(string(ready.SessionID))
	if err != nil {
		t.Fatalf("ready.session_id %q: %v", ready.SessionID, err)
	}

	// What the store was asked: this device, this session, the client's cursor.
	req := <-s.hellos
	if req.DeviceID != s.caller.DeviceID || req.SessionID != sessionID {
		t.Errorf("Hello was asked about device %s session %s, want %s / %s",
			req.DeviceID, req.SessionID, s.caller.DeviceID, sessionID)
	}
	if req.Cursor == nil || *req.Cursor != 41207 {
		t.Errorf("Hello cursor = %v, want 41207", req.Cursor)
	}

	// And the hub was handed the same binding. That it was handed it BEFORE
	// `ready` went out is TestAttachRunsBeforeReadyIsWritten's, which pins
	// the order on the wire rather than on a race.
	sess := <-s.attached
	if sess.ID != sessionID || sess.UserID != s.caller.UserID || sess.DeviceID != s.caller.DeviceID {
		t.Errorf("attached session %+v does not match the binding", sess)
	}
}

// ATTACH BEFORE READY, pinned on the wire. The stub's Attach writes a frame
// through the session it was handed, and the client must see that frame
// FIRST and `ready` second: writes on one connection are serialised, so the
// order the client reads them in is the order the door made the two calls.
// Move Attach below the `ready` write in serveSession and this fails every
// run, not one run in a thousand — a `select`/`default` on a buffered channel
// cannot say that, because the server reaches Attach nanoseconds after
// `ready` either way.
func TestAttachRunsBeforeReadyIsWritten(t *testing.T) {
	s := newStubs(t)
	marker := wire.ServerResyncRequired{Reason: wire.ResyncReasonCursorTooOld, LogSeq: testHead}
	s.onAttach = func(sess *Session) {
		if err := sess.Send(testCtx(t), marker); err != nil {
			t.Errorf("send from inside Attach: %v", err)
		}
	}
	srv := serve(t, s.deps())

	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	sendText(t, conn, helloFor(s, nil))

	first := readServer(t, conn)
	if _, isReady := first.(wire.ServerReady); isReady {
		t.Fatal("ready was on the wire before Attach ran: a message committing in between is neither delivered live nor on the page the client requests on ready")
	}
	if got, ok := first.(wire.ServerResyncRequired); !ok || got != marker {
		t.Fatalf("first frame = %+v, want the frame Attach wrote", first)
	}
	if _, ok := readServer(t, conn).(wire.ServerReady); !ok {
		t.Fatal("ready did not follow the frame Attach wrote")
	}
}

func TestHelloWithoutACursorIsAHelloWithoutACursor(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatal(err)
	}
	sendText(t, conn, helloFor(s, nil))
	if _, ok := readServer(t, conn).(wire.ServerReady); !ok {
		t.Fatal("no ready")
	}
	if req := <-s.hellos; req.Cursor != nil {
		t.Errorf("an absent resume_from_log_seq reached the store as %d", *req.Cursor)
	}
}

func TestHelloRefusesAnUnsupportedWireVersion(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	// CANT-106: wireVersionMin is 1, and so is the wire schema's own minimum on
	// ClientHello.wire_version — the two floors coincide, so there is no longer
	// an integer that is both a well-formed frame and below this server's
	// supported window. wireVersionMin-1 (0) used to probe that low side; it now
	// fails at DECODE with a "malformed frame" close and no ServerError frame
	// at all, a different observable shape from the graceful
	// wire_version_unsupported path this loop asserts — see
	// reject_client_hello_wire_version_zero in schema/vectors/vectors.json for
	// that case instead. Only the high side — a version this server does not
	// speak YET, still perfectly well-formed — remains reachable here.
	for _, v := range []int64{wire.WireVersion + 1} {
		conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
		if err != nil {
			t.Fatal(err)
		}
		h := helloFor(s, nil)
		h.WireVersion = v
		sendText(t, conn, h)

		e, ok := readServer(t, conn).(wire.ServerError)
		if !ok {
			t.Fatalf("wire_version %d: expected an error frame", v)
		}
		if e.Code != wire.ErrorCodeWireVersionUnsupported || e.Retryable {
			t.Errorf("wire_version %d: got %s retryable=%v, want wire_version_unsupported non-retryable", v, e.Code, e.Retryable)
		}
		expectClose(t, conn, websocket.StatusPolicyViolation)
	}
	select {
	case <-s.hellos:
		t.Error("the store was asked about a hello the version check refused")
	default:
	}
}

func TestHelloRefusesAnotherDevicesID(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatal(err)
	}
	h := helloFor(s, nil)
	h.DeviceID = wire.Uuid(uuid.New().String())
	sendText(t, conn, h)

	e, ok := readServer(t, conn).(wire.ServerError)
	if !ok {
		t.Fatal("expected an error frame")
	}
	if e.Code != wire.ErrorCodeUnauthorized || e.Retryable {
		t.Errorf("got %s retryable=%v, want unauthorized non-retryable", e.Code, e.Retryable)
	}
	expectClose(t, conn, websocket.StatusPolicyViolation)
	select {
	case <-s.attached:
		t.Error("a session that failed its binding was attached")
	default:
	}
}

func TestTheFirstKnownFrameMustBeAHello(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	t.Run("a ping first closes the socket", func(t *testing.T) {
		conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
		if err != nil {
			t.Fatal(err)
		}
		sendText(t, conn, wire.Ping{ID: "p-0"})
		expectClose(t, conn, websocket.StatusPolicyViolation)
	})

	t.Run("an unknown frame type first is ignored", func(t *testing.T) {
		conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
		if err != nil {
			t.Fatal(err)
		}
		sendText(t, conn, `{"type":"dance","tempo":120}`)
		sendText(t, conn, helloFor(s, nil))
		if _, ok := readServer(t, conn).(wire.ServerReady); !ok {
			t.Error("a hello after an unknown frame was not answered with ready")
		}
	})
}

func TestASilentSocketIsClosedAtTheHelloDeadline(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	// PER SERVER, NOT PER PACKAGE (CANT-115). This was a write to a package
	// variable that an earlier test's server goroutine was still reading.
	d.HelloTimeout = 200 * time.Millisecond
	srv := serve(t, d)

	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatal(err)
	}
	// ITS OWN CODE, AND NOT 1008 (CANT-122). This is the one transient close
	// among the sites that used to share a bare 1008; the other five are
	// client bugs, and CANT-31's record makes a bare 1008 terminal on the
	// strength of this one no longer being among them. expectClose compares
	// the status exactly, so reverting awaitHello to StatusPolicyViolation
	// fails here rather than in a client that has stopped reconnecting.
	if reason := expectClose(t, conn, statusHelloTimeout); !strings.Contains(reason, "hello") {
		t.Errorf("close reason %q does not say what was expected", reason)
	}
}

// The number is the contract: it is written into CANT-31's record and onto
// CANT-35 and CANT-42, and two client implementations switch on it. A renumber
// here without those three is the divergence the record exists to prevent.
func TestTheHelloTimeoutCodeIsTheRecordedOne(t *testing.T) {
	if statusHelloTimeout != 4002 {
		t.Errorf("statusHelloTimeout = %d; the record, CANT-35 and CANT-42 all say 4002", statusHelloTimeout)
	}
	// 4001 is hub.StatusRevoked, spelled as a number because this package does
	// not import the hub and a test is no reason to start.
	if statusHelloTimeout == statusHeartbeatTimeout || statusHelloTimeout == 4001 {
		t.Errorf("statusHelloTimeout (%d) collides with another private-range code", statusHelloTimeout)
	}
}

// Deps carrying no deadline falls back to the exported default — the same
// zero-means-default MaxFrameBytes and the heartbeat dial already follow.
//
// THIS IS THE READ SIDE OF CANT-115's RACE, and the reason it is worth a test
// rather than a comment. The deadline is resolved per session out of Deps, so
// the 200 ms the test above needs belongs to that server alone: it cannot
// reach this server's goroutine however the two interleave, which is exactly
// what a package-level variable could not promise.
func TestTheHelloDeadlineFallsBackToTheDefaultWhenUnconfigured(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	if d.HelloTimeout != 0 {
		t.Fatalf("stub Deps carries a hello deadline (%s); this test is about the zero value", d.HelloTimeout)
	}
	srv := serve(t, d)

	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	// Well past the 200 ms the deadline test sets on its own server, and far
	// short of DefaultHelloTimeout. A socket still open here is one holding
	// its own deadline rather than a deadline the package shares.
	time.Sleep(time.Second)

	sendText(t, conn, helloFor(s, nil))
	if _, ok := readServerWithin(t, conn, 5*time.Second).(wire.ServerReady); !ok {
		t.Error("a hello a second after accept was not answered with ready; the default deadline did not stand")
	}
}

// --- the frame loop --------------------------------------------------------

func TestPingIsAnsweredWithPong(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())
	conn, _ := open(t, srv, s)

	sendText(t, conn, wire.Ping{ID: "p-1"})
	pong, ok := readServer(t, conn).(wire.Pong)
	if !ok {
		t.Fatal("expected a pong")
	}
	if pong.ID != "p-1" {
		t.Errorf("pong.id = %q, want the ping's id", pong.ID)
	}
	if pong.At == nil {
		t.Error("pong carries no server time")
	}
}

func TestSendIsAckedFromWhatTheStoreWrote(t *testing.T) {
	s := newStubs(t)
	// The store answers with a DIFFERENT conversation than the frame names —
	// the replayed-key case messages.go describes — and the ack must follow
	// the store, never the request.
	s.sent = store.Sent{
		ID: uuid.New(), ConversationID: uuid.New(), Seq: 7, LogSeq: testHead + 1,
		At: time.Date(2026, 9, 12, 9, 30, 0, 250_000_000, time.UTC), Duplicate: true,
	}
	srv := serve(t, s.deps())
	conn, _ := open(t, srv, s)

	clientID, conv, reply, upload := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	text := "hello from the door"
	replyID := wire.Uuid(reply.String())
	sendText(t, conn, wire.ClientSend{
		ClientID: wire.Uuid(clientID.String()), ConversationID: wire.Uuid(conv.String()),
		Text: &text, ReplyToMessageID: &replyID,
		Attachments: []wire.OutboundAttachment{{Kind: "image", UploadID: wire.Uuid(upload.String())}},
	})

	ack, ok := readServer(t, conn).(wire.ServerAck)
	if !ok {
		t.Fatal("expected an ack")
	}
	if string(ack.ClientID) != clientID.String() || string(ack.MessageID) != s.sent.ID.String() ||
		string(ack.ConversationID) != s.sent.ConversationID.String() ||
		ack.Seq != 7 || ack.LogSeq != testHead+1 || string(ack.At) != "2026-09-12T09:30:00.250Z" {
		t.Errorf("ack = %+v, not built from Sent %+v", ack, s.sent)
	}
	if ack.Duplicate == nil || !*ack.Duplicate {
		t.Error("a replayed send was acked without duplicate: true")
	}

	m := <-s.sends
	switch {
	case m.AuthorID != s.caller.UserID:
		t.Errorf("author = %s, want the bound account", m.AuthorID)
	case m.SenderDeviceID == nil || *m.SenderDeviceID != s.caller.DeviceID:
		t.Errorf("sender device = %v, want the bound device", m.SenderDeviceID)
	case m.ClientID != clientID || m.ConversationID != conv:
		t.Errorf("ids: client %s conv %s", m.ClientID, m.ConversationID)
	case m.Text == nil || *m.Text != text:
		t.Errorf("text = %v", m.Text)
	case m.ReplyTo == nil || *m.ReplyTo != reply:
		t.Errorf("reply_to = %v", m.ReplyTo)
	case len(m.Attachments) != 1 || m.Attachments[0].Kind != "image" || m.Attachments[0].UploadID != upload:
		t.Errorf("attachments = %+v", m.Attachments)
	}
}

func TestARefusedSendCarriesTheStoresCodeAndTheClientID(t *testing.T) {
	s := newStubs(t)
	s.sendErr = store.ErrNotAMember
	srv := serve(t, s.deps())
	conn, _ := open(t, srv, s)

	clientID := uuid.New()
	sendText(t, conn, wire.ClientSend{
		ClientID: wire.Uuid(clientID.String()), ConversationID: wire.Uuid(uuid.New().String()),
	})
	e, ok := readServer(t, conn).(wire.ServerError)
	if !ok {
		t.Fatal("expected an error frame")
	}
	// THE CODE IS THE STORE'S. This test may name it; the door may not.
	if string(e.Code) != "not_a_member" || e.Retryable {
		t.Errorf("got %s retryable=%v", e.Code, e.Retryable)
	}
	if e.ClientID == nil || string(*e.ClientID) != clientID.String() {
		t.Errorf("error.client_id = %v, want %s so the outbox can mark the right message", e.ClientID, clientID)
	}

	// A refused send does not end the session.
	sendText(t, conn, wire.Ping{ID: "still-here"})
	if pong, ok := readServer(t, conn).(wire.Pong); !ok || pong.ID != "still-here" {
		t.Error("the session did not survive a refused send")
	}
}

func TestAMalformedFrameClosesTheSession(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())

	t.Run("a frame the generated decoder refuses", func(t *testing.T) {
		conn, _ := open(t, srv, s)
		sendText(t, conn, `{"type":"ping"}`) // no id
		if reason := expectClose(t, conn, websocket.StatusPolicyViolation); !strings.Contains(reason, "malformed") {
			t.Errorf("close reason %q does not name the fault", reason)
		}
	})

	t.Run("a binary frame", func(t *testing.T) {
		conn, _ := open(t, srv, s)
		if err := conn.Write(testCtx(t), websocket.MessageBinary, []byte(`{"type":"ping","id":"b"}`)); err != nil {
			t.Fatal(err)
		}
		expectClose(t, conn, websocket.StatusPolicyViolation)
	})

	t.Run("a second hello", func(t *testing.T) {
		conn, _ := open(t, srv, s)
		sendText(t, conn, helloFor(s, nil))
		expectClose(t, conn, websocket.StatusPolicyViolation)
	})
}

func TestAnUnknownFrameTypeIsIgnored(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())
	conn, _ := open(t, srv, s)

	sendText(t, conn, `{"type":"dance","tempo":120}`)
	sendText(t, conn, wire.Ping{ID: "after"})
	if pong, ok := readServer(t, conn).(wire.Pong); !ok || pong.ID != "after" {
		t.Error("an unknown frame type cost the session")
	}
}

func TestAnOversizeFrameIsRefused(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	d.MaxFrameBytes = 512
	srv := serve(t, d)
	conn, _ := open(t, srv, s)

	big := strings.Repeat("x", 2048)
	sendText(t, conn, wire.ClientSend{
		ClientID: wire.Uuid(uuid.New().String()), ConversationID: wire.Uuid(uuid.New().String()), Text: &big,
	})
	expectClose(t, conn, websocket.StatusMessageTooBig)
	select {
	case <-s.sends:
		t.Error("an oversize frame reached the store")
	default:
	}
}

func TestReadAndTypingGoToTheHub(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())
	conn, _ := open(t, srv, s)

	sendText(t, conn, wire.ClientRead{ConversationID: wire.Uuid(uuid.New().String()), UpToSeq: 3})
	if _, ok := (<-s.handled).(wire.ClientRead); !ok {
		t.Error("read did not reach Handle")
	}
	sendText(t, conn, wire.ClientTyping{ConversationID: wire.Uuid(uuid.New().String()), State: wire.TypingStateStart})
	if _, ok := (<-s.handled).(wire.ClientTyping); !ok {
		t.Error("typing did not reach Handle")
	}
	// The answer to the hub's sibling probe is the hub's too (CANT-375).
	sendText(t, conn, wire.Pong{ID: "probe-1"})
	if p, ok := (<-s.handled).(wire.Pong); !ok || p.ID != "probe-1" {
		t.Error("pong did not reach Handle")
	}
}

func TestDetachRunsWhenTheSessionEnds(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())
	conn, ready := open(t, srv, s)

	attached := <-s.attached
	_ = conn.Close(websocket.StatusNormalClosure, "bye")

	select {
	case detached := <-s.detached:
		if detached != attached || detached.ID.String() != string(ready.SessionID) {
			t.Error("detach was handed a different session than attach")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("detach did not run after the client closed")
	}
}

// The hub's write side: a frame pushed into a session from outside its read
// loop reaches the client, decodes, and is the frame that was sent.
func TestASessionCanBeWrittenToFromOutsideItsLoop(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())
	conn, _ := open(t, srv, s)
	sess := <-s.attached

	want := wire.ServerResyncRequired{Reason: wire.ResyncReasonCursorTooOld, LogSeq: testHead}
	if err := sess.Send(testCtx(t), want); err != nil {
		t.Fatal(err)
	}
	got, ok := readServer(t, conn).(wire.ServerResyncRequired)
	if !ok || got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// --- the heartbeat (CANT-23) ------------------------------------------------
//
// R1's production dial (35 s / 2 missed) would make every test below
// minute-long. These use the wire schema's own floor instead — interval 5,
// limit 1, heartbeatWindow's 10 s — the smallest dial the generated decoder
// readServer/open read `ready` through will still accept (ServerReady's
// heartbeat_interval_sec has a hard minimum of 5), so the tests exercise the
// real formula end to end rather than a shortcut that only looks like it.

const (
	testHeartbeatInterval = 5
	testHeartbeatLimit    = 1
)

func testHeartbeatWindow() time.Duration {
	return heartbeatWindow(testHeartbeatInterval, testHeartbeatLimit)
}

// openWithHeartbeat is open with the package's fast test dial armed, for
// every test below that cares about the watchdog rather than the wire values
// themselves (TestReadyCarriesTheConfiguredHeartbeatDial covers those).
func openWithHeartbeat(t *testing.T, s *stubs) (*websocket.Conn, wire.ServerReady) {
	t.Helper()
	d := s.deps()
	d.HeartbeatIntervalSec = testHeartbeatInterval
	d.MissedPongLimit = testHeartbeatLimit
	return open(t, serve(t, d), s)
}

// Clause 1 of CANT-23's Done-when: the interval comes from the server.
func TestReadyCarriesTheConfiguredHeartbeatDial(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	d.HeartbeatIntervalSec = 7
	d.MissedPongLimit = 3
	conn, ready := open(t, serve(t, d), s)
	defer conn.CloseNow()

	if ready.HeartbeatIntervalSec != 7 || ready.MissedPongLimit != 3 {
		t.Errorf("ready = %d s / %d, want the configured 7 s / 3", ready.HeartbeatIntervalSec, ready.MissedPongLimit)
	}
}

// Deps carrying neither field falls back to the exported defaults — the same
// zero-means-default MaxFrameBytes already follows.
func TestReadyFallsBackToTheDefaultHeartbeatDialWhenUnconfigured(t *testing.T) {
	s := newStubs(t)
	srv := serve(t, s.deps())
	conn, ready := open(t, srv, s)
	defer conn.CloseNow()

	if ready.HeartbeatIntervalSec != DefaultHeartbeatIntervalSec || ready.MissedPongLimit != DefaultMissedPongLimit {
		t.Errorf("ready = %d s / %d, want the defaults %d s / %d",
			ready.HeartbeatIntervalSec, ready.MissedPongLimit, DefaultHeartbeatIntervalSec, DefaultMissedPongLimit)
	}
}

// Clause 2: two missed pongs — the announced window — severs the socket, with
// the reconnect-eligible status this file's own doc names, and the session
// detaches from the hub exactly as any other closed session does.
func TestASilentSessionIsSeveredAtTheHeartbeatWindowAndDetaches(t *testing.T) {
	s := newStubs(t)
	conn, _ := openWithHeartbeat(t, s)
	defer conn.CloseNow()

	attached := <-s.attached // proves detach below is proving something

	reason := expectCloseWithin(t, conn, statusHeartbeatTimeout, testHeartbeatWindow()+5*time.Second)
	if !strings.Contains(reason, "heartbeat") {
		t.Errorf("close reason %q does not name the cause", reason)
	}

	select {
	case detached := <-s.detached:
		if detached != attached {
			t.Error("detach was handed a different session than attach")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a heartbeat-severed session did not detach from the hub")
	}
}

// A pong does not keep a session alive (CANT-375). The server's sibling probe
// makes inbound pongs routine, and if one reset the watchdog, a dead client
// whose probes something in between answered would never be severed.
func TestPongsDoNotKeepASessionAlive(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	d.HeartbeatIntervalSec = testHeartbeatInterval
	d.MissedPongLimit = testHeartbeatLimit
	d.Handle = func(context.Context, *Session, wire.ClientFrame) {}
	conn, _ := open(t, serve(t, d), s)
	defer conn.CloseNow()

	window := testHeartbeatWindow()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			// Errors are the close this test is waiting for.
			_ = conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"pong","id":"p"}`))
			select {
			case <-stop:
				return
			case <-time.After(window / 10):
			}
		}
	}()
	defer func() { close(stop); <-done }()

	expectCloseWithin(t, conn, statusHeartbeatTimeout, window+3*time.Second)
}

// lines is a log sink a test can read while the server is still writing it.
type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// closed returns the "session closed" lines written so far.
func (l *lines) closed() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range bytes.Split(l.b.Bytes(), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["msg"] == "session closed" {
			out = append(out, m)
		}
	}
	return out
}

// The close line carries the cause Session.Close was given (CANT-375): the
// status and reason the server chose, and not whatever error the read loop ran
// into. A watchdog close still says heartbeat timeout.
func TestTheCloseLineCarriesTheCauseTheServerChose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		close  func(*Session)
		status websocket.StatusCode
		reason string
	}{
		{"Session.Close", func(s *Session) { go func() { _ = s.Close(4003, "superseded") }() }, 4003, "superseded"},
		{"watchdog", func(*Session) {}, statusHeartbeatTimeout, "heartbeat timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStubs(t)
			log := &lines{}
			d := s.deps()
			d.Logger = slog.New(slog.NewJSONHandler(log, nil))
			d.HeartbeatIntervalSec = testHeartbeatInterval
			d.MissedPongLimit = testHeartbeatLimit
			conn, _ := open(t, serve(t, d), s)
			defer conn.CloseNow()

			tc.close(<-s.attached)
			expectCloseWithin(t, conn, tc.status, testHeartbeatWindow()+5*time.Second)
			select {
			case <-s.detached:
			case <-time.After(15 * time.Second):
				t.Fatal("no detach")
			}

			got := log.closed()
			if len(got) != 1 {
				t.Fatalf("session closed lines = %v, want exactly one", got)
			}
			if got[0]["reason"] != tc.reason || got[0]["status"] != float64(tc.status) {
				t.Errorf("close line = %v, want reason %q status %d", got[0], tc.reason, tc.status)
			}
		})
	}
}

// A session that pings on schedule outlives several windows on repeated
// resets — not on some longer absolute session lifetime, which is the bug a
// test that only waits ONE window could not tell apart from this.
func TestPingingOnScheduleSurvivesSeveralHeartbeatWindows(t *testing.T) {
	s := newStubs(t)
	conn, _ := openWithHeartbeat(t, s)
	defer conn.CloseNow()

	window := testHeartbeatWindow()
	deadline := time.Now().Add(2*window + 2*time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		id := fmt.Sprintf("p-%d", i)
		sendText(t, conn, wire.Ping{ID: id})
		pong, ok := readServerWithin(t, conn, 5*time.Second).(wire.Pong)
		if !ok || pong.ID != id {
			t.Fatalf("ping %s: expected the matching pong, got %+v (ok=%v)", id, pong, ok)
		}
		time.Sleep(window / 3)
	}
}

// The heartbeat clock starts at `ready` and nowhere earlier
// (docs/decisions/cant-24-resume.md's "What CANT-102 inherits"). A socket
// that is slow to say hello — up to just under what would be a heartbeat
// window, were the clock (wrongly) already running — is still answered with
// a normal `ready` once it does, rather than found already severed.
func TestHeartbeatClockDoesNotStartBeforeReady(t *testing.T) {
	s := newStubs(t)
	d := s.deps()
	d.HeartbeatIntervalSec = testHeartbeatInterval
	d.MissedPongLimit = testHeartbeatLimit

	window := testHeartbeatWindow()
	// Long enough to hold the socket open past the window below, and set on
	// this server alone (CANT-115) rather than on a variable every other
	// server in the binary is reading.
	d.HelloTimeout = window + 5*time.Second
	srv := serve(t, d)

	conn, _, err := dial(t, srv, subprotocolV1, tokenProto(s.token))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	// No hello yet, so no `ready` yet — if the watchdog had wrongly started
	// at accept, it would fire here, before the window is even up.
	time.Sleep(window - 2*time.Second)

	sendText(t, conn, helloFor(s, nil))
	ready, ok := readServerWithin(t, conn, 5*time.Second).(wire.ServerReady)
	if !ok {
		t.Fatal("no ready after a late hello — the session was severed before it, so the heartbeat clock ran before ready")
	}
	if ready.HeartbeatIntervalSec != testHeartbeatInterval || ready.MissedPongLimit != testHeartbeatLimit {
		t.Fatalf("ready = %d s / %d, want the configured %d s / %d",
			ready.HeartbeatIntervalSec, ready.MissedPongLimit, testHeartbeatInterval, testHeartbeatLimit)
	}
}

// heartbeatWindow multiplies unboundedly: the wire schema leaves
// missed_pong_limit with no maximum, and cmd/catenary's missedPongLimitCeiling
// (1000) is what actually keeps an operator value inside int64 nanoseconds —
// this package has no ceiling of its own to test. What it pins is the
// arithmetic that ceiling exists for: sane at the ceiling, and genuinely
// wrapping to a negative duration on the value the review found, so a future
// change to either number has to look at this again rather than rediscover
// the bug in production.
func TestHeartbeatWindowArithmetic(t *testing.T) {
	if w, want := heartbeatWindow(90, missedPongLimitCeilingForTest), 90*(missedPongLimitCeilingForTest+1)*time.Second; w != want {
		t.Errorf("heartbeatWindow(90, %d) = %v, want %v", missedPongLimitCeilingForTest, w, want)
	}
	// cmd/catenary's heartbeatBoundsFrom refuses this value; recorded here so
	// the reason it must keeps matching what this function actually does.
	if w := heartbeatWindow(90, 200_000_000); w > 0 {
		t.Errorf("heartbeatWindow(90, 200_000_000) = %v, want a wrapped (negative) duration — "+
			"if this now stays positive, cmd/catenary's missedPongLimitCeiling may no longer need to be as tight as it is", w)
	}
}

// missedPongLimitCeilingForTest mirrors cmd/catenary's missedPongLimitCeiling.
// Not imported — cmd/catenary is package main and cannot be imported, and the
// constant is small and stable enough that a literal here, named to say what
// it is, is clearer than a cross-package indirection would be.
const missedPongLimitCeilingForTest = 1000
