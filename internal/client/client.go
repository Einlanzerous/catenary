// Package client is a Go Catenary client: the socket and its heartbeat, the
// /sync catch-up, and the five client obligations of CANT-24's decision record
// (docs/decisions/cant-24-resume.md), cited below by number.
//
// WHERE IT LIVES, AND WHY HERE (CANT-102). Three callers need one client and
// must not grow three: CANT-102's kill test in cmd/catenary, CANT-27's soak and
// chaos harness, and the deployed-path idle measurement CANT-23 still owes — an
// hour of idle through the real tunnel, pointed at an external URL with a real
// token. So it is not a _test file, the base URL and the credential are
// parameters, and it sits under the service module's internal/, which both
// cmd/catenary and the server/ module can import: Go applies the internal rule
// to the IMPORT PATH, and github.com/magos/catenary/server/... is under
// github.com/magos/catenary/ — the same reasoning that put internal/wire here
// (CANT-82).
//
// IT IS NOT THE PRODUCT'S CLIENT. CANT-35 (TypeScript) and CANT-42 (Dart) are,
// and CANT-46 checks them. This one exists to be measured against the server's
// own record of what it committed, so it renders nothing, holds everything in a
// Journal, and says exactly what it did.
//
// THE OBLIGATIONS.
//
//  1. Persist before render — Journal; a page lands under one lock.
//  2. The cursor moves on a /sync page's log_seq and on nothing else. Live
//     frames are applied by message id, a later record replaces an earlier
//     one, and every cursor move is monotonic — applyPage, applyLive.
//  3. Catch-up is re-entrant, and ends on a has_more:false page whose request
//     was issued after the most recent trigger. Triggers are a reconnect,
//     `ready`, `resync_required`, CatchUp, CANT-103's introduction discard and
//     an own-user `receipt` — catchUp.
//  4. `ready.log_seq` below the cursor means wipe and bootstrap from 0, and a
//     page requested before the wipe is dropped rather than applied over it —
//     onReady.
//  5. Renames, membership changes and `muted` arrive on catch-up and never
//     live. CatchUp is the hook for a client's own policy of catching up
//     sooner.
//
// CANT-103'S RULES 1–4 (docs/decisions/cant-103-conversation-introduction.md;
// numbered as CANT-35's record and the TypeScript client number them), which
// amend obligation 5 for a conversation's FIRST message (CANT-171):
//
//  1. A `message` naming a conversation or an author the journal does not hold
//     is discarded, never buffered and never a placeholder, and pulls a
//     catch-up — applyLive. Stats.IntroductionDiscards counts them.
//  2. That catch-up runs to has_more:false — obligation 3 already.
//  3. A trigger during a running catch-up re-arms its end condition — also
//     obligation 3, and Faults.IgnoreRetrigger is its negative control.
//  4. A `conversation` or `user` frame is applied idempotently by id, and moves
//     no cursor — session's two arms, applyIntroduction.
//
// A LIVE `receipt` IS CANT-35 RULING 4 → B, as the TypeScript client does it:
// one naming this device's own user pulls a catch-up, and `first_unread_seq`
// moves only when a page lands; one naming anybody else is a no-op for the
// store. Nothing is inferred from the ABSENCE of a receipt.
//
// And the two the record states outside the list: nothing is derived from
// `ready.log_seq` about streaming (every `ready` is treated as resumed: false,
// which is always correct), and a retried send reuses its client_id — Send takes
// the frame as the caller built it and never mints one.
//
// THE /sync A RECONNECT NEEDS IS ISSUED BESIDE THE UPGRADE, not after `ready`:
// Run pulls the reconnect trigger before it dials, so the catch-up goroutine
// requests its page while the socket is still being established.
//
// FAULTS. Each field of Faults deliberately breaks one obligation. They exist
// so that an assertion claiming zero loss or zero duplication can be shown to
// fail against a client that deserves it: a measurement nobody has seen say
// "not zero" is a claim about the instrument, not about the system.
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/magos/catenary/internal/wire"
)

const (
	subprotocolV1          = "catenary.v1"
	tokenSubprotocolPrefix = "catenary.token."

	dialTimeout  = 30 * time.Second
	writeTimeout = 10 * time.Second
	syncTimeout  = 30 * time.Second

	// maxFrameBytes bounds one inbound frame. A `message` frame is one
	// message; nothing the server sends approaches this.
	maxFrameBytes = 8 << 20
	// maxSyncBody bounds one /sync response: MaxSyncLimit messages with their
	// conversations and users, with a wide margin.
	maxSyncBody = 64 << 20

	defaultClientInfo = "catenary-go-client"
	defaultBackoffMin = 250 * time.Millisecond
	defaultBackoffMax = 5 * time.Second
)

var (
	// ErrKilled is what Run returns after Kill.
	ErrKilled = errors.New("client: killed")
	// ErrNotConnected is Send without an open socket, or Read without a ready
	// session.
	ErrNotConnected = errors.New("client: no socket is open")
	// ErrSessionEnded is a Send whose socket closed before it was answered.
	// The outcome is unknown; retrying with the SAME client_id is safe.
	ErrSessionEnded = errors.New("client: the session ended before the send was answered")
	// ErrSendInFlight is a second Send with a client_id still awaiting its
	// answer on this client.
	ErrSendInFlight = errors.New("client: a send with this client_id is already awaiting its answer")
)

// SendError is a send the server refused with an `error` frame.
type SendError struct{ Frame wire.ServerError }

func (e *SendError) Error() string {
	return fmt.Sprintf("client: send refused: %s: %s", e.Frame.Code, e.Frame.Message)
}

// Faults deliberately break one obligation each. The zero value is a correct
// client. Never set outside a test that is proving an assertion can fail.
type Faults struct {
	// CursorOnLiveFrames breaks obligation 2: a live `message` frame moves
	// the cursor to its log_seq. R1's client did this, before ruling 5.
	CursorOnLiveFrames bool

	// DedupeByLogSeq breaks obligation 2's dedupe rule: a record counts as
	// new exactly when its log_seq is above the cursor, whatever its id. Also
	// R1's shape. It counts a message twice when a page re-carries one that
	// arrived live, and drops a CANT-92 re-emission as already held.
	DedupeByLogSeq bool

	// EndCatchUpEarly breaks obligation 3: catch-up ends on the first
	// has_more:false page, even one requested before the latest trigger.
	EndCatchUpEarly bool
	// IgnoreRetrigger breaks CANT-103 rule 3: a trigger pulled while a
	// catch-up is running is dropped instead of re-arming its end condition, so
	// a catch-up that ends on an in-flight page bounded below the discarded
	// message never returns it. The TypeScript client's `ignoreRetrigger`.
	IgnoreRetrigger bool

	// SkipWipe breaks obligation 4: on `ready.log_seq` below the cursor the
	// client re-syncs from 0 and keeps its store and its (monotonic) cursor.
	SkipWipe bool
	// RefreshUnlocked breaks record §2's single-flight: a refresh neither
	// takes the Journal's lock nor waits behind anyone holding it, so
	// concurrent refreshers each present the same refresh token.
	RefreshUnlocked bool

	// NoChain breaks record §3: a proposal is minted and sent but never
	// written down, and a refresh presents the held token whatever came
	// before — CANT-124's client, with a proposal it forgets. One lost
	// response then leaves it presenting a spent token.
	NoChain bool
	// ProposeAfresh breaks §3's other half: a token presented again gets a
	// newly minted proposal instead of the one it was first presented with,
	// so a delayed original and its retry race to two different successors.
	ProposeAfresh bool
	// Unbounded breaks record §3's bound (CANT-127): both suppressors are off,
	// so an automatic refresh goes out whenever one is due, however long the
	// credential has been unsettled and whether or not Catenary has answered —
	// which is what every client did before that ticket. Left on over a dead
	// network it mints one link per dial, which is the measurement criterion 1
	// is a claim against.
	Unbounded bool

	// PresentRefusedToken breaks record §5's refused-token row (CANT-129): an
	// access token Catenary's own 401 on /sync has already refused is dialed
	// with, and presented on every catch-up, exactly as every client did before
	// that ticket — two requests per dial that the server is certain to refuse,
	// ~1,440 an hour per device, which is the measurement CANT-129's criterion 2
	// is a claim against.
	PresentRefusedToken bool
	// NeverPresentRefusedToken is CANT-129's WITHDRAWN first proposal: a refused
	// token is never presented again at all, the one /sync per refresh hold
	// included. It reads as the stricter rule and it STALLS THE CLIENT FOR GOOD
	// — that one /sync is the only thing that reopens CANT-127's gate for a
	// client with no socket, so the second failed attempt is the last attempt
	// the client ever makes and a healed /refresh is never noticed. The negative
	// control for the rule's own engine.
	NeverPresentRefusedToken bool

	// NeverTerminal removes CANT-123's terminal branch: every close
	// reconnects and a refused refresh is retried, as before that ticket.
	// AlwaysTerminal makes it unconditional: any session that ends, ends the
	// client. They are the two negative controls for record §4, one in each
	// direction.
	NeverTerminal  bool
	AlwaysTerminal bool

	// KeepHeldConversation breaks obligation 1's "a later record replaces an
	// earlier one" for conversations (CANT-46): a `Conversation` served for a
	// conversation the journal already holds is dropped and the held record
	// stays, on a page and on a live frame alike. Messages and the cursor are
	// untouched, so the client keeps the `first_unread_seq` and `head_seq` it
	// had before and is still clean under Compare — the one fault whose whole
	// effect is on state Compare does not read, which is why the convergence
	// rig's pairwise SameState needs it as its control. The TypeScript
	// client's `keepHeldConversation`.
	KeepHeldConversation bool

	// HelloInstead, when set, is written in place of the hello — a frame
	// that is not a hello, or a hello naming the wrong device or wire
	// version. AfterReady, when set, is written once, straight after `ready`
	// — a second hello, or bytes that are not a frame at all. Both exist so
	// the REAL server can be made to produce each close record §4 lists.
	HelloInstead []byte
	AfterReady   []byte

	// ResetOnAnyReady and NoJitter break CANT-35 ruling 3 → B (CANT-170), one
	// rule each, and restore the client as it was before it. ResetOnAnyReady
	// resets the dial ramp after ANY session that reached `ready`, however
	// briefly, so a path that answers `ready` and drops at once is redialed at
	// the floor for ever. NoJitter waits exactly the nominal backoff, so a
	// cohort severed together redials in step.
	ResetOnAnyReady bool
	NoJitter        bool

	// StrictDecode breaks CANT-177: everything Catenary sends — each socket
	// frame, each /sync page, the /enroll and /refresh bodies — is decoded by
	// the SERVER's strict decoder, as every receive site was before that
	// ticket. A client-open enum value this wire version does not define then
	// fails the whole decode: an `error` frame with a new code is dropped
	// unanswered, so the 1008 after it reads as bare and stops the client, and
	// a /sync page carrying a new conversation kind is refused for ever.
	StrictDecode bool
}

// Config is everything a Client needs that is not durable. BaseURL and an
// enrolled Journal are required; everything else has a default.
//
// THERE IS NO CREDENTIAL HERE, deliberately (CANT-121). It lives in the
// Journal, because it changes — every refresh rotates it — and a restart that
// could be handed one through Config would be handed the enrollment-time pair,
// which after a rotation is the spent one. See Journal.credential.
type Config struct {
	// BaseURL is the server's origin, http:// or https://, e.g.
	// https://catenary.example.org. /ws and /sync are appended.
	BaseURL string
	// ClientInfo goes on the hello for the server's log. Never parsed.
	ClientInfo string

	// Journal is the durable state, and it must already hold a credential:
	// NewJournal then Journal.Enroll for a first run, the journal of a killed
	// client to restart it.
	Journal *Journal

	// HTTPClient carries both /sync and the upgrade. Nil means a plain
	// client; requests are bounded by their own contexts.
	HTTPClient *http.Client
	// Logger receives the client's own account of itself. Nil discards.
	Logger *slog.Logger

	// SyncLimit is the page size /sync is asked for. Zero is the server's.
	SyncLimit int

	// ExtraHeaders rides on every HTTP request (/sync) and on the WebSocket
	// upgrade itself, ALONGSIDE Authorization and Sec-WebSocket-Protocol —
	// never in place of them. CANT-109's reason to exist: the deployed
	// router sits behind Cloudflare Access, which refuses a request before
	// it ever reaches this service unless it carries the Access
	// service-token headers, on the upgrade exactly as much as on /sync — an
	// upgrade IS an HTTP request, and Access gates the router, not a route.
	// Nil is a plain client with nothing extra, which is the correct Config
	// for a local server Access does not sit in front of.
	ExtraHeaders http.Header

	// BackoffMin and BackoffMax bound the reconnect and catch-up retry
	// backoff, which doubles from the one to the other. Zero means 250 ms and
	// 5 s. The reconnect's wait is jittered in [0.8d, d] and its ramp resets
	// only after a session stayed ready for a heartbeat interval (backoff.go).
	BackoffMin, BackoffMax time.Duration
	// Jitter is where each reconnect wait's draw comes from: four bytes per
	// wait, read through unitFromBytes. Nil means crypto/rand. It exists so a
	// test can hold every draw at its minimum, the worst case for dial counts.
	// A reader that fails gives the maximum draw — the nominal wait, which is
	// never above the ceiling.
	Jitter io.Reader

	// ReadyTimeout bounds the SILENCE between the upgrade and `ready`
	// (CANT-407), restarting on each frame. The heartbeat starts at `ready`,
	// so nothing else gives up on a socket that died in between. Zero means
	// 30 s, which is what everything deployed uses.
	ReadyTimeout time.Duration

	// Refresh turns on CANT-31's record §1: a proactive refresh before a dial
	// whenever less than max(60 s, ⅓ of the served lifetime) remains, and a
	// reactive one — single-flight, then ONE retry — on Catenary's own 401
	// from /sync.
	//
	// OFF BY DEFAULT, AND THE RIGS LEAVE IT OFF (CANT-31 criterion 39). The
	// hazard that rule was written against — a rotation whose response is
	// lost, which a harness that kills clients produces on purpose, leaving a
	// client to present a spent token and revoke a real device — is what the
	// proposed-successor exchange closes (CANT-125, CANT-126). The criterion
	// stands regardless: a rig measures reconnects, and a refresh is not one.
	Refresh bool
	// Rand is where a proposed successor's 32 bytes come from. Nil means
	// crypto/rand, and nothing but a test has a reason to say otherwise: it
	// exists so a test can be a device whose generator repeats itself.
	Rand io.Reader
	// Now is the device's wall clock. Nil means time.Now. It exists so a test
	// can be a device whose clock is wrong, or one that slept.
	Now func() time.Time
	// Pause is how the client sleeps between the polls of CANT-129's wait, and
	// nil is time.After — which is what everything deployed uses. It reports
	// whether it waited d out, false meaning ctx ended first.
	//
	// IT EXISTS FOR A CLOCK THAT MUST MOVE WHILE THE CLIENT IS SILENT. A client
	// holding a refused token sends nothing for up to fifteen minutes, so a test
	// whose Now only advances when the transport is asked for something would
	// freeze exactly where the deadline is — and a wait on a wall-clock deadline
	// that never arrives is not the rule under test. A test's Pause advances its
	// own clock by d and returns at once, which buys the simulated quarter-hour
	// for nothing. Nothing else in the client sleeps through this seam.
	Pause func(ctx context.Context, d time.Duration) bool

	Faults Faults
}

// Stats counts what the client did. Cumulative over the Client's life.
type Stats struct {
	Dials      int // connection attempts
	DialErrors int
	Readys     int // `ready` frames received — sessions established
	Resyncs    int // `resync_required` frames received
	Discards   int // `ready.log_seq` below the cursor (obligation 4)
	LiveFrames int // `message` frames applied
	// IntroductionDiscards counts the live `message` frames CANT-103 rule 1
	// discarded because the journal held neither their conversation nor their
	// author — each one a catch-up trigger. The TypeScript client's
	// `introductionDiscards`, so a soak reports it the same for both cohorts.
	IntroductionDiscards int
	Pages                int // /sync pages applied or dropped
	SyncErrors           int
	// SyncsBeforeReady counts /sync requests issued while a connection
	// attempt had not yet received `ready`.
	SyncsBeforeReady int
	PingsSent        int
	PongsReceived    int
	HeartbeatSevers  int // sockets this client severed for unanswered pings
	// Refreshes counts rotations THIS client performed and persisted.
	// RefreshesSkipped counts the times it took the single-flight lock and
	// found the pair already rotated by someone else — the outcome that
	// lock exists to produce.
	Refreshes        int
	RefreshesSkipped int
	RefreshErrors    int
	// RefreshWalkBacks counts Catenary's 401s that were NOT terminal: a token
	// other than the oldest was refused, and the walk stepped back (CANT-126).
	RefreshWalkBacks int
	// ChainLength is how many refresh requests this device has sent and not seen
	// answered (CANT-127): record §3's chain, and the walk it owes on return.
	//
	// NOT A COUNTER, AND THE ONLY NUMBER HERE THAT GOES DOWN. It is read from
	// the Journal when Status is asked, not accumulated on the Client, because it
	// is durable state shared with every other context over the credential — an
	// answer collapses it to zero, whoever got the answer.
	ChainLength int
	// RefreshesHeldUnreachable and RefreshesHeldBackoff count the automatic
	// refreshes CANT-127's two suppressors did not make: the gate, because
	// Catenary has not answered this context since the last send, and the
	// backoff, because the delay counted from that send has not elapsed. A held
	// refresh is NEVER counted in RefreshErrors — nobody made it, so it did not
	// fail.
	RefreshesHeldUnreachable int
	RefreshesHeldBackoff     int
	// DialsWithheld and SyncsWithheld count the requests CANT-129's rule did not
	// make while Catenary's own 401 had refused the access token they would have
	// carried: one per poll of the wait, which is the rate they would have gone
	// out at. A withheld request is not an error either — nobody made it, so
	// nothing failed — and it is not logged per poll, for the reason the rule
	// exists at all.
	DialsWithheld int
	SyncsWithheld int
	// DialsOnPairChange counts the dial waits CANT-368's rule skipped or ended
	// because the pair changed: a backoff after a dial that never opened, or
	// CANT-129's refused dial poll. The catch-up loop's sleep is not counted.
	DialsOnPairChange int
	Undecodable       int
	LastRTT           time.Duration
	LastClose         string

	// CloseStatuses counts how each session this client HELD has ended —
	// a session that actually opened a socket, whether or not it reached
	// `ready` — keyed by the WebSocket close code the peer sent, or -1 when
	// it ended with no close frame at all: a network cut, a `kill -9` on the
	// other end, or Sever. A pure DIAL failure is not in here at all: it
	// never held a session to end, and Stats.DialErrors already counts it —
	// folding it into the -1 bucket too would count it twice under two
	// names. Keyed by int rather than websocket.StatusCode so a caller
	// outside this package (CANT-27's harness) reads it without importing
	// coder/websocket. CANT-35's table is what every code here means: 1001
	// drain, 1012 head-unreadable, 4000 heartbeat timeout, 4002 hello timeout
	// (CANT-122), 4003 superseded (CANT-374), -1 abnormal — all six the same
	// "reconnect with backoff" bucket this client already treats them as.
	CloseStatuses map[int]int
}

// Status is a point-in-time view of a Client.
type Status struct {
	// Terminal names which terminal state the client is in, if any, and the
	// observation that put it there (CANT-123). A client that is merely
	// between dials — however long its backoff has grown — is NotTerminal.
	Terminal Terminal
	// RefreshHold names why no automatic refresh is being made (CANT-127), and
	// is RefreshNotHeld for a settled credential. It is a THIRD thing, beside a
	// dial backoff that has grown to its ceiling and either terminal: the client
	// is connecting normally and declining to spend a link it cannot afford.
	RefreshHold RefreshHold
	// TokenRefused is CANT-129: Catenary's own 401 on /sync has refused the
	// access token the client currently holds, so it is not dialed with and is
	// presented once per refresh hold.
	//
	// A FIELD BESIDE RefreshHold AND NOT A FOURTH VALUE OF IT. The two are
	// orthogonal and co-occur in every combination: a refused token waits out
	// RefreshHeldBackoff, waits out RefreshHeldUnreachable, and is still refused
	// at the end of a hold when nothing holds the refresh at all. One enum would
	// have to lose one of them or misreport the other.
	TokenRefused bool
	// NextRefreshAt is `last_sent_at + min(15 min, 5 s × 2^(n−1))`: when
	// CANT-127's backoff next allows an automatic refresh, and so also when
	// CANT-129's one /sync per hold goes out. THE ZERO TIME for a credential
	// with an empty chain or no stamp — record §3 reads an absent stamp as
	// elapsed, and there is no time to name for a wait that is already over.
	NextRefreshAt time.Time

	Stats
	Connected         bool // a socket is open
	Ready             bool // and has received `ready`
	SessionID         wire.Uuid
	HeartbeatInterval time.Duration
	MissedPongLimit   int
	// CaughtUp is true when no trigger is outstanding: the last catch-up
	// ended on a page requested after the most recent trigger.
	CaughtUp  bool
	Cursor    int64
	HasCursor bool
	Messages  int
	Wipes     int
}

// Client is one device's connection. Safe for concurrent use.
type Client struct {
	cfg        Config
	j          *Journal
	log        *slog.Logger
	http       *http.Client
	httpBase   string
	wsURL      string
	backoffMin time.Duration
	backoffMax time.Duration
	// now and sleep are Run's clock and its wait between dials: time.Now and
	// time.After, except in a test that drives Run under a fake clock. Neither
	// is Config.Pause, whose rigs charge a fixed cost per call. readyAt is when
	// the current session's `ready` arrived, by now; written and read only on
	// Run's goroutine, which is also the one session runs on.
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) bool
	readyAt time.Time

	// gateMu makes a gate decision and its log line one step (CANT-179): see
	// holdNow. Taken before j.credMu and c.mu, never while holding either; the
	// refresh's single-flight lock may already be held, and is never taken under it.
	gateMu sync.Mutex

	// killed is written under j.mu (Kill), so a journal write either lands
	// before the death or not at all.
	killed atomic.Bool
	// wake nudges the catch-up goroutine; capacity one, sends never block.
	wake chan struct{}

	mu sync.Mutex
	// gen counts triggers; doneGen is the trigger the last completed
	// catch-up satisfied. Caught up is gen == doneGen.
	gen, doneGen uint64
	// from0 is SkipWipe's re-sync: the next catch-up starts at 0.
	from0 bool
	// inPass is true while catchUp is paging; IgnoreRetrigger reads it.
	inPass      bool
	running     bool
	cancel      context.CancelFunc
	connecting  bool
	conn        *websocket.Conn
	ready       bool
	sessionID   wire.Uuid
	interval    time.Duration
	missedLimit int
	pingSeq     uint64
	outstanding map[string]time.Time
	waiters     map[wire.Uuid]chan sendResult
	stats       Stats
	terminal    Terminal
	// answeredAt is when CATENARY ITSELF last answered THIS context, on the
	// device wall clock, and the zero value is "not yet" (CANT-127's gate; see
	// markAnswered for what counts). Per-Client and in memory on purpose: it is
	// this context's evidence of reachability, and a second tab's evidence is
	// not this one's. What crosses processes is the persisted stamp it is
	// compared against.
	answeredAt time.Time
	// gateKnown and gateWasOpen are the last gate state this context LOGGED, so
	// the two INFO lines are one per transition rather than one per attempt.
	// warnedLongChain is the same for the one WARN a chain past 64 links gets.
	gateKnown       bool
	gateWasOpen     bool
	warnedLongChain bool
	// refused is the access token CATENARY ITSELF refused on /sync (CANT-129),
	// and "" for none. Per-Client and in memory on purpose, like answeredAt: it
	// is this context's evidence about one token, it is keyed on that token so a
	// rotation by anybody ends it, and a fresh context learns it again with its
	// first /sync rather than reading a value three clients would have to keep
	// consistent with the pair.
	refusedToken string
	// pairWaits is every pending wait CANT-368's rule may end (pairchange.go).
	pairWaits map[*pairWait]struct{}

	nmu     sync.Mutex
	changed chan struct{}
}

type sendResult struct {
	ack wire.ServerAck
	err error
}

// New builds a client. It does nothing until Run.
func New(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" {
		return nil, errors.New("client: BaseURL is required")
	}
	if cfg.Journal == nil {
		return nil, ErrNoCredential
	}
	if _, ok := cfg.Journal.Credential(); !ok {
		return nil, ErrNoCredential
	}
	u, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("client: BaseURL: %w", err)
	}
	ws := *u
	switch u.Scheme {
	case "http":
		ws.Scheme = "ws"
	case "https":
		ws.Scheme = "wss"
	default:
		return nil, fmt.Errorf("client: BaseURL scheme %q, want http or https", u.Scheme)
	}
	ws.Path += "/ws"

	c := &Client{
		cfg:        cfg,
		j:          cfg.Journal,
		log:        cfg.Logger,
		http:       cfg.HTTPClient,
		httpBase:   u.String(),
		wsURL:      ws.String(),
		backoffMin: cfg.BackoffMin,
		backoffMax: cfg.BackoffMax,
		now:        time.Now,
		sleep:      sleepFor,
		wake:       make(chan struct{}, 1),
		waiters:    map[wire.Uuid]chan sendResult{},
		changed:    make(chan struct{}),
		pairWaits:  map[*pairWait]struct{}{},
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	if c.http == nil {
		c.http = &http.Client{}
	}
	if c.backoffMin <= 0 {
		c.backoffMin = defaultBackoffMin
	}
	if c.backoffMax < c.backoffMin {
		c.backoffMax = max(defaultBackoffMax, c.backoffMin)
	}
	if c.cfg.ClientInfo == "" {
		c.cfg.ClientInfo = defaultClientInfo
	}
	return c, nil
}

// Journal is the client's durable state, for a restart after Kill.
func (c *Client) Journal() *Journal { return c.j }

// credential is the pair to present NOW. It is re-read from the Journal at
// every use and never cached on the Client, so a rotation written by this
// client or by another context sharing the store is what the next dial and
// the next /sync carry. New guarantees there is one, and nothing removes it.
func (c *Client) credential() Credential {
	cred, _ := c.j.Credential()
	return cred
}

// rotate is Journal.Rotate behind the Kill guard: nothing a killed client had
// in flight reaches the Journal, and a refresh response is no exception.
func (c *Client) rotate(next Credential) error {
	if err := c.persist(next); err != nil {
		return err
	}
	c.noteRotation()
	return nil
}

func (c *Client) persist(next Credential) error {
	c.j.mu.Lock()
	defer c.j.mu.Unlock()
	if c.killed.Load() {
		return ErrKilled
	}
	return c.j.Rotate(next)
}

// Run connects, keeps the socket alive with the announced heartbeat,
// reconnects with backoff when it drops, and runs catch-up on every trigger,
// until ctx is cancelled or Kill is called. It returns ErrKilled after Kill and
// ctx's error otherwise.
func (c *Client) Run(ctx context.Context) error {
	c.mu.Lock()
	switch {
	case c.running:
		c.mu.Unlock()
		return errors.New("client: Run is already running")
	case c.killed.Load():
		c.mu.Unlock()
		return ErrKilled
	case c.terminal.Kind != NotTerminal:
		// A terminal client does not run again. A relaunch is a NEW Client
		// over the same Journal (record §6), not this one retried.
		term := c.terminal
		c.mu.Unlock()
		return &TerminalError{term}
	}
	ctx, cancel := context.WithCancel(ctx)
	c.running, c.cancel = true, cancel
	c.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.catchUpLoop(ctx)
	}()

	backoff := c.backoffMin
	for ctx.Err() == nil {
		// A RECONNECT IS A TRIGGER, PULLED BEFORE THE DIAL. The catch-up
		// goroutine issues its /sync now, beside the upgrade, rather than a
		// round trip later on `ready` — which is still a trigger of its own,
		// so the page that ends catch-up is one requested after it.
		//
		// AND THE PROACTIVE REFRESH COMES BEFORE BOTH (CANT-124), so neither
		// the upgrade nor the /sync beside it presents a pair known to be
		// about to die.
		//
		// NOT RefreshIfDue (CANT-127). This is an attempt the client makes on
		// its own initiative, once per dial, so it is the one the bound is on:
		// while the credential is unsettled it waits for Catenary to answer
		// this context, and for the delay counted from the last send.
		//
		// AND NEITHER GOES OUT WITH A TOKEN CATENARY HAS REFUSED (CANT-129).
		// Its own 401 on /sync has said this access token cannot open a
		// socket, and nothing but a different pair changes that — so the
		// upgrade and the proactive refresh both wait here, at the dial
		// cadence, until the pair changes or the context ends. The one request
		// the hold does allow belongs to catchUpLoop, because what needs its
		// answer is the gate.
		if !c.waitWhileRefused(ctx, withheldDial) {
			break
		}
		switch err := c.refreshDueWhenAllowed(ctx); {
		case errors.Is(err, errRefreshHeld):
			// EXPECTED, AND NOT LOGGED PER ATTEMPT. As a plain error this would
			// be one line per dial — ~720 an hour on a dead network, which is
			// the stream the bound exists to remove. The gate's own two INFO
			// lines say when it closed and when it opened.
		case err != nil:
			c.log.Info("proactive refresh failed; dialing with the held pair", "error", err)
		}
		// A refused proactive refresh may have just made the client terminal,
		// which cancels ctx. Stop HERE, before counting a dial that would
		// never touch the network and a dial error for it.
		if ctx.Err() != nil {
			break
		}
		c.mu.Lock()
		c.stats.Dials++
		c.connecting = true
		c.triggerLocked()
		c.mu.Unlock()
		c.wakeCatchUp()
		c.notify()

		c.readyAt = time.Time{}
		presented := c.credential().AccessToken
		opened, readied, preceding, err := c.session(ctx, presented)
		c.mu.Lock()
		// RULING 3 → B'S STABILITY RULE (CANT-170), measured now, at the end:
		// how long this session stayed ready, against the interval its own
		// `ready` announced.
		stable := resetsRamp(readied, c.now().Sub(c.readyAt), c.interval) ||
			readied && c.cfg.Faults.ResetOnAnyReady
		if err != nil {
			c.stats.LastClose = err.Error()
			// opened=false is a pure dial failure — DialErrors already
			// counts it, and CloseStatuses' -1 bucket exists for a session
			// that opened and then ended with no close frame, not for one
			// that never opened at all.
			if opened {
				if c.stats.CloseStatuses == nil {
					c.stats.CloseStatuses = map[int]int{}
				}
				c.stats.CloseStatuses[int(websocket.CloseStatus(err))]++
			}
		}
		c.mu.Unlock()
		c.notify()
		if ctx.Err() != nil {
			break
		}

		// RECORD §4: WHAT THIS CLOSE MEANS (CANT-123). Only a session that
		// opened has a close to read — a dial that failed, a 401 on the
		// upgrade included, reconnects, and the /sync beside it is what finds
		// out whether the credential is gone (§5, in refresh).
		verdict := reconnect
		if opened {
			var why string
			verdict, why = classifyClose(websocket.CloseStatus(err), preceding)
			switch {
			case c.cfg.Faults.NeverTerminal:
				verdict = reconnect
			case c.cfg.Faults.AlwaysTerminal:
				verdict, why = stopProtocolFailure, "fault: every close is terminal"
			}
			if verdict == stopProtocolFailure {
				c.stop(Terminal{Kind: TerminalProtocol, Reason: why})
				break
			}
		}
		// CANT-35 RULING 3 → B, as web/src/transport does it. The ramp resets
		// only after a session that stayed ready for a heartbeat interval; one
		// that readied and dropped sooner advances it like a failed dial.
		// `error{internal}` waits the maximum, and that wait is jittered too.
		// Every wait is drawn in [0.8d, d], never above d.
		if stable {
			backoff = c.backoffMin
		}
		if verdict == reconnectAtMaximum {
			backoff = c.backoffMax
		}
		wait := backoff
		if !c.cfg.Faults.NoJitter {
			wait = jitteredWait(backoff, c.draw())
		}
		c.log.Info("session ended; reconnecting", "error", err, "backoff", wait)
		// CANT-368 RULING 2: ONLY A DIAL THAT NEVER OPENED CARRIES A TOKEN, the
		// one it presented. A session that opened keeps its jittered wait
		// whether or not the pair rotated while it was up, so a server restart
		// does not have rotated clients redial at once.
		waiting := ""
		if !opened {
			waiting = presented
		}
		if c.unlessPairChanges(ctx, waiting, func(wctx context.Context) { c.sleep(wctx, wait) }) {
			c.countDialOnPairChange()
		}
		if !stable {
			backoff = advance(backoff, c.backoffMax)
		}
	}
	cancel()
	wg.Wait()
	c.mu.Lock()
	c.running, c.connecting = false, false
	c.mu.Unlock()
	c.notify()
	if c.killed.Load() {
		return ErrKilled
	}
	c.mu.Lock()
	term := c.terminal
	c.mu.Unlock()
	if term.Kind != NotTerminal {
		return &TerminalError{term}
	}
	return ctx.Err()
}

// stop puts the client in a terminal state and ends Run. The first terminal
// wins: a close code and a refused refresh can race, and the one that was
// observed first is the one Status goes on naming. Nothing is deleted — not
// the credential, not the local store.
func (c *Client) stop(t Terminal) {
	c.mu.Lock()
	if c.terminal.Kind == NotTerminal {
		c.terminal = t
	}
	cancel := c.cancel
	c.mu.Unlock()
	c.log.Warn("terminal: this client will not reconnect", "kind", t.Kind.String(), "reason", t.Reason)
	if cancel != nil {
		cancel()
	}
	c.notify()
}

// Kill is `kill -9`: the client stops at once, with no close handshake, and
// nothing it had in flight — a page, a live frame — reaches the Journal after
// this returns. Restart with a new Client over Journal().
func (c *Client) Kill() {
	c.j.mu.Lock()
	c.killed.Store(true)
	c.j.mu.Unlock()
	c.mu.Lock()
	cancel, conn := c.cancel, c.conn
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.CloseNow()
	}
	c.notify()
}

// Sever ends the current session abruptly — no close handshake, the same as a
// network drop — without stopping Run: the reconnect loop redials with
// backoff, exactly as it does after any other lost session, and catch-up
// covers whatever the gap turns out to hold. It is a no-op when no session is
// open.
//
// KILL CANNOT DO THIS: Kill is `kill -9` on the CLIENT and stops Run for
// good. CANT-27's reconnect storm needs every client to drop its socket at
// once and then reconnect on its own, which is a capability Kill and Close
// both lack — Kill ends the client, Close is a graceful handshake the network
// event this simulates never sends.
func (c *Client) Sever() {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		_ = conn.CloseNow()
	}
}

// Close stops the client politely: a normal close handshake, then Run returns.
func (c *Client) Close() {
	c.mu.Lock()
	cancel, conn := c.cancel, c.conn
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "bye")
	}
	if cancel != nil {
		cancel()
	}
}

// CatchUp is a trigger (obligation 5's "own policy"): catch-up runs from the
// cursor, and CaughtUp is false until it ends on a page requested after this.
func (c *Client) CatchUp() { c.trigger() }

// trigger is obligation 3's trigger, pulled on its own.
func (c *Client) trigger() {
	c.mu.Lock()
	c.triggerLocked()
	c.mu.Unlock()
	c.wakeCatchUp()
	c.notify()
}

// triggerLocked is every trigger: a running catch-up will not end on a page
// requested before it (CANT-103 rule 3), and an idle one starts. The caller
// holds c.mu, then wakes the catch-up goroutine and notifies.
func (c *Client) triggerLocked() {
	if c.cfg.Faults.IgnoreRetrigger && c.inPass {
		return
	}
	c.gen++
}

// Send writes a `send` frame on the open socket and waits for its `ack`, or
// for the `error` frame naming its client_id (a *SendError). The frame goes as
// the caller built it: a retry is the same frame, client_id included.
func (c *Client) Send(ctx context.Context, f wire.ClientSend) (wire.ServerAck, error) {
	ch := make(chan sendResult, 1)
	c.mu.Lock()
	conn := c.conn
	switch {
	case conn == nil:
		c.mu.Unlock()
		return wire.ServerAck{}, ErrNotConnected
	case c.waiters[f.ClientID] != nil:
		c.mu.Unlock()
		return wire.ServerAck{}, ErrSendInFlight
	}
	c.waiters[f.ClientID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.waiters[f.ClientID] == ch {
			delete(c.waiters, f.ClientID)
		}
		c.mu.Unlock()
	}()

	if err := c.write(ctx, conn, f); err != nil {
		return wire.ServerAck{}, fmt.Errorf("client: send: %w", err)
	}
	select {
	case r := <-ch:
		return r.ack, r.err
	case <-ctx.Done():
		return wire.ServerAck{}, ctx.Err()
	}
}

// Read writes a `read` frame on a ready session and returns: the server
// answers a receipt with a `receipt` frame to everybody, not with an ack to
// the reader, so there is nothing to wait for. ON A READY SESSION, not merely
// an open socket — a frame written between the upgrade and `ready` is not one
// the server has agreed to take — and ErrNotConnected otherwise. This device's
// own `first_unread_seq` moves when the catch-up its own receipt triggers
// lands (onReceipt), never here.
func (c *Client) Read(ctx context.Context, f wire.ClientRead) error {
	c.mu.Lock()
	conn, ready := c.conn, c.ready
	c.mu.Unlock()
	if conn == nil || !ready {
		return ErrNotConnected
	}
	if err := c.write(ctx, conn, f); err != nil {
		return fmt.Errorf("client: read: %w", err)
	}
	return nil
}

// Status is a point-in-time view.
func (c *Client) Status() Status {
	// BEFORE EITHER LOCK: the hold is read from the Journal and from this
	// Client's own state, and it takes both of those locks itself. Quietly,
	// because being asked for a status must not write a log line — which is
	// why the refused mark is read quietly here too (CANT-129).
	hold, chain := c.refreshHoldQuiet(), c.j.chainLen()
	refused, next := c.refusedNow(false), c.nextRefreshAt()
	c.mu.Lock()
	s := Status{
		Stats:             c.stats,
		Connected:         c.conn != nil,
		Ready:             c.ready,
		SessionID:         c.sessionID,
		HeartbeatInterval: c.interval,
		MissedPongLimit:   c.missedLimit,
		CaughtUp:          c.gen == c.doneGen,
		Terminal:          c.terminal,
		RefreshHold:       hold,
		TokenRefused:      refused,
		NextRefreshAt:     next,
	}
	s.ChainLength = chain
	// s.Stats is a value copy of c.stats, but a map field copies its header,
	// not its contents: without this clone, s.CloseStatuses would still alias
	// the live map and a caller reading it after unlocking could race the
	// next session's write.
	s.CloseStatuses = maps.Clone(c.stats.CloseStatuses)
	c.mu.Unlock()
	c.j.mu.Lock()
	s.Cursor, s.HasCursor, s.Messages, s.Wipes = c.j.cursor, c.j.hasCursor, len(c.j.messages), c.j.wipes
	c.j.mu.Unlock()
	return s
}

// Holds reports whether the journal holds a message.
func (c *Client) Holds(id wire.Uuid) bool {
	c.j.mu.Lock()
	defer c.j.mu.Unlock()
	_, ok := c.j.messages[id]
	return ok
}

// Message returns the held record for an id.
func (c *Client) Message(id wire.Uuid) (wire.Message, bool) {
	c.j.mu.Lock()
	defer c.j.mu.Unlock()
	m, ok := c.j.messages[id]
	return m, ok
}

// Snapshot copies the journal.
func (c *Client) Snapshot() Snapshot { return c.j.Snapshot() }

// Await blocks until pred returns true or ctx ends. pred is re-evaluated after
// every change the client makes, so it should read through Status, Holds and
// Message rather than cache.
func (c *Client) Await(ctx context.Context, pred func() bool) error {
	for {
		// The channel is taken BEFORE pred runs, so a change that lands
		// between the two still wakes this loop.
		c.nmu.Lock()
		ch := c.changed
		c.nmu.Unlock()
		if pred() {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *Client) notify() {
	c.nmu.Lock()
	close(c.changed)
	c.changed = make(chan struct{})
	c.nmu.Unlock()
}

func (c *Client) wakeCatchUp() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// --- the socket ------------------------------------------------------------

// session runs one socket from dial to close. opened reports whether a real
// socket ever existed — false only for a dial failure, which is not a close
// status at all (Stats.DialErrors already counts it, and CANT-27's review
// found it double-counted into CloseStatuses' -1 bucket before this).
// readied reports whether it got as far as `ready`.
func (c *Client) session(ctx context.Context, accessToken string) (opened, readied bool, preceding *wire.ServerError, err error) {
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	// HTTPHeader RIDES ON THE UPGRADE REQUEST ITSELF (CANT-109): a nil map
	// here is safe — coder/websocket substitutes an empty http.Header before
	// it ever reaches the request, so this is exactly as inert as omitting
	// the field when ExtraHeaders is unset.
	conn, resp, err := websocket.Dial(dctx, c.wsURL, &websocket.DialOptions{
		HTTPClient:   c.http,
		HTTPHeader:   c.cfg.ExtraHeaders,
		Subprotocols: []string{subprotocolV1, tokenSubprotocolPrefix + accessToken},
	})
	cancel()
	if err != nil {
		c.mu.Lock()
		c.stats.DialErrors++
		c.mu.Unlock()
		if resp != nil {
			return false, false, nil, fmt.Errorf("client: dial: %s: %w", resp.Status, err)
		}
		return false, false, nil, fmt.Errorf("client: dial: %w", err)
	}
	conn.SetReadLimit(maxFrameBytes)

	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	if c.killed.Load() {
		_ = conn.CloseNow()
		return true, false, nil, ErrKilled
	}

	// THE HELLO IS WRITTEN BEFORE THE SOCKET IS PUBLISHED. The server closes
	// a session whose first known frame is not a hello with 1008, and Send
	// writes to whatever c.conn holds — so until the hello is on the wire
	// c.conn stays nil, and a Send racing a reconnect gets ErrNotConnected
	// instead of severing the session it raced (PR #51's review;
	// TestNoFrameCanPrecedeTheHello). Frames after the hello and before
	// `ready` still go out, as the wire allows.
	c.j.mu.Lock()
	var resume *wire.LogSeq
	if c.j.hasCursor {
		v := c.j.cursor
		resume = &v
	}
	c.j.mu.Unlock()
	info := c.cfg.ClientInfo
	hello := wire.ClientHello{
		WireVersion: wire.WireVersion, DeviceID: c.credential().DeviceID,
		ResumeFromLogSeq: resume, ClientInfo: &info,
	}
	if raw := c.cfg.Faults.HelloInstead; raw != nil {
		err = conn.Write(sctx, websocket.MessageText, raw)
	} else {
		err = c.write(sctx, conn, hello)
	}
	if err != nil {
		_ = conn.CloseNow()
		return true, false, nil, fmt.Errorf("client: hello: %w", err)
	}

	c.mu.Lock()
	c.conn, c.ready, c.outstanding = conn, false, map[string]time.Time{}
	c.mu.Unlock()
	defer c.endSession(conn)
	// Kill reads c.conn after setting killed, so one of the two sees the
	// other: a kill racing the dial or the hello never leaves a socket open
	// behind it. One that lands before this point has also cancelled ctx,
	// which ends a hello write still in flight.
	if c.killed.Load() {
		return true, false, nil, ErrKilled
	}
	if ctx.Err() != nil {
		return true, false, nil, ctx.Err()
	}

	quiet := c.cfg.ReadyTimeout
	if quiet <= 0 {
		quiet = dialTimeout
	}
	for {
		// UNTIL `ready`, THE READ ITSELF IS BOUNDED (CANT-407). An expired
		// read context closes the socket with no close frame, which is
		// record §4's abnormal closure: reconnect with backoff.
		rctx, rcancel := sctx, context.CancelFunc(func() {})
		if !readied {
			rctx, rcancel = context.WithTimeout(sctx, quiet)
		}
		_, data, err := conn.Read(rctx)
		silent := !readied && errors.Is(rctx.Err(), context.DeadlineExceeded)
		rcancel()
		if err != nil {
			if silent {
				c.log.Warn("severing: the socket opened and no ready arrived", "silence", quiet)
			}
			return true, readied, preceding, fmt.Errorf("client: read: %w", err)
		}
		// EVERY FRAME CLEARS IT, and only a session-level `error` sets it
		// again below: record §4's *preceded by* is the LAST frame before
		// the close, carrying no client_id.
		preceding = nil
		// AS A CLIENT (CANT-177): an error code, a resync reason or a kind a
		// later server adds decodes to "unknown" and the frame is handled, as
		// in every other client. Refusing it would drop the frame unanswered —
		// and an `error` dropped here never precedes the close that follows it.
		decoded, err := c.cfg.Faults.decodeFromServer("ServerFrame", data)
		if err != nil {
			c.mu.Lock()
			c.stats.Undecodable++
			c.mu.Unlock()
			c.log.Warn("server frame the generated decoder refuses", "error", err)
			continue
		}
		f, _ := decoded.(wire.ServerFrame)
		// CATENARY ANSWERED THIS CONTEXT (CANT-127's gate). A frame the generated
		// decoder ACCEPTS is Catenary's — a proxy, a captive portal or a hop in
		// front cannot produce one — and that is true of a tag this wire version
		// does not know (f == nil) as much as of one it does, because the decoder
		// validated it either way. One it REFUSES is not an answer, and the
		// continue above is before this line on purpose.
		c.markAnswered()
		if f == nil {
			continue // an unknown tag: ignored, as every decoder is told to
		}
		switch v := f.(type) {
		case wire.ServerReady:
			readied = true
			c.readyAt = c.now()
			c.onReady(v)
			go c.heartbeat(sctx, conn, time.Duration(v.HeartbeatIntervalSec)*time.Second, int(v.MissedPongLimit))
			if raw := c.cfg.Faults.AfterReady; raw != nil {
				_ = conn.Write(sctx, websocket.MessageText, raw)
			}
		case wire.Ping:
			_ = c.write(sctx, conn, wire.Pong{ID: v.ID})
		case wire.Pong:
			c.mu.Lock()
			if at, ok := c.outstanding[v.ID]; ok {
				c.stats.LastRTT = time.Since(at)
				delete(c.outstanding, v.ID)
			}
			c.stats.PongsReceived++
			c.mu.Unlock()
		case wire.ServerMessageFrame:
			c.applyLive(v.Message)
		case wire.ServerConversationFrame:
			c.applyIntroduction(&v.Conversation, nil)
		case wire.ServerUserFrame:
			c.applyIntroduction(nil, &v.User)
		case wire.ServerReceipt:
			c.onReceipt(v)
		case wire.ServerResyncRequired:
			// A trigger (obligation 3). Nothing else: the cursor is the last
			// page's high water, so a catch-up from it covers the gap by
			// construction.
			c.mu.Lock()
			c.stats.Resyncs++
			c.triggerLocked()
			c.mu.Unlock()
			c.wakeCatchUp()
			c.notify()
		case wire.ServerAck:
			c.answer(v.ClientID, sendResult{ack: v})
		case wire.ServerError:
			if v.ClientID != nil {
				c.answer(*v.ClientID, sendResult{err: &SendError{Frame: v}})
			} else {
				preceding = &v
				c.log.Warn("server error", "code", v.Code, "message", v.Message)
			}
		}
	}
}

func (c *Client) endSession(conn *websocket.Conn) {
	_ = conn.CloseNow()
	c.mu.Lock()
	if c.conn == conn {
		c.conn, c.ready = nil, false
	}
	waiters := c.waiters
	c.waiters = map[wire.Uuid]chan sendResult{}
	c.mu.Unlock()
	for _, ch := range waiters {
		ch <- sendResult{err: ErrSessionEnded}
	}
	c.notify()
}

func (c *Client) answer(id wire.Uuid, r sendResult) {
	c.mu.Lock()
	ch := c.waiters[id]
	delete(c.waiters, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- r
	}
}

// onReady is the trigger `ready` is, after obligation 4's check.
func (c *Client) onReady(r wire.ServerReady) {
	// OBLIGATION 4. The server's log is behind the cursor: a restore, or the
	// wrong server. Wiped under the journal lock, and the epoch moves, so a
	// page already requested from the old cursor is dropped rather than
	// landing on the empty store — which would set the cursor to that page's
	// high water with none of the messages below it.
	c.j.mu.Lock()
	discard := c.j.hasCursor && r.LogSeq < c.j.cursor
	if discard && !c.cfg.Faults.SkipWipe && !c.killed.Load() {
		c.j.resetLocked()
		c.j.wipes++
	}
	c.j.mu.Unlock()

	c.mu.Lock()
	c.ready, c.connecting = true, false
	c.sessionID = r.SessionID
	c.interval = time.Duration(r.HeartbeatIntervalSec) * time.Second
	c.missedLimit = int(r.MissedPongLimit)
	c.stats.Readys++
	if discard {
		c.stats.Discards++
		if c.cfg.Faults.SkipWipe {
			c.from0 = true
		}
	}
	// `ready{resumed: false}` is a trigger, and in wire version 1 every
	// `ready` is one: `resumed: true` is treated as false, which is always
	// correct. Counted and triggered under one lock, so no observer sees a
	// `ready` without its trigger.
	c.triggerLocked()
	c.mu.Unlock()
	c.wakeCatchUp()
	c.notify()
	c.log.Info("ready", "session_id", r.SessionID, "head", r.LogSeq, "discard", discard,
		"heartbeat_interval_sec", r.HeartbeatIntervalSec, "missed_pong_limit", r.MissedPongLimit)
}

// heartbeat pings every announced interval and severs the socket itself once
// missed_pong_limit pings are outstanding, rather than waiting for the OS to
// notice a half-open connection (R1 §3).
func (c *Client) heartbeat(ctx context.Context, conn *websocket.Conn, interval time.Duration, limit int) {
	if interval <= 0 {
		return
	}
	if limit < 1 {
		limit = 1
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		if c.conn != conn {
			c.mu.Unlock()
			return
		}
		if n := len(c.outstanding); n >= limit {
			c.stats.HeartbeatSevers++
			c.mu.Unlock()
			c.log.Warn("severing: pings unanswered", "outstanding", n, "missed_pong_limit", limit)
			_ = conn.CloseNow()
			return
		}
		c.pingSeq++
		id := "hb-" + strconv.FormatUint(c.pingSeq, 10)
		c.outstanding[id] = time.Now()
		c.stats.PingsSent++
		c.mu.Unlock()
		if err := c.write(ctx, conn, wire.Ping{ID: id}); err != nil {
			return
		}
	}
}

func (c *Client) write(ctx context.Context, conn *websocket.Conn, f any) error {
	if c.killed.Load() {
		return ErrKilled
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, b)
}

// --- the journal writes ------------------------------------------------------

// applyLive is a `message` frame: applied and rendered by id (obligation 2),
// and the cursor does not move — unless it names a conversation or an author
// the journal does not hold (CANT-103 rule 1). That one is DISCARDED, never
// buffered and never a placeholder, and pulls a catch-up: the page that
// catch-up lands carries the message together with its conversation and its
// users, so nothing is lost by dropping it here, and nothing is ever held
// that cannot be rendered.
func (c *Client) applyLive(m wire.Message) {
	c.j.mu.Lock()
	if c.killed.Load() {
		c.j.mu.Unlock()
		return
	}
	_, conv := c.j.conversations[m.ConversationID]
	_, author := c.j.users[m.AuthorID]
	if !conv || !author {
		c.j.mu.Unlock()
		c.mu.Lock()
		c.stats.IntroductionDiscards++
		c.triggerLocked()
		c.mu.Unlock()
		c.wakeCatchUp()
		c.notify()
		return
	}
	c.recordLocked(m)
	if c.cfg.Faults.CursorOnLiveFrames && (!c.j.hasCursor || m.LogSeq > c.j.cursor) {
		c.j.cursor, c.j.hasCursor = m.LogSeq, true
	}
	c.j.mu.Unlock()
	c.mu.Lock()
	c.stats.LiveFrames++
	c.mu.Unlock()
	c.notify()
}

// applyIntroduction is a `conversation` or `user` frame (CANT-103 rule 4):
// applied idempotently by id — a later record replaces an earlier one — and the
// cursor does not move. A session that already holds the conversation receives
// the introduction anyway, and this is why that is harmless.
func (c *Client) applyIntroduction(cv *wire.Conversation, u *wire.User) {
	c.j.mu.Lock()
	if c.killed.Load() {
		c.j.mu.Unlock()
		return
	}
	if cv != nil {
		c.putConversationLocked(*cv)
	}
	if u != nil {
		c.j.users[u.ID] = *u
	}
	c.j.mu.Unlock()
	c.notify()
}

// putConversationLocked holds a served conversation: a later record replaces
// an earlier one, by id. The caller holds c.j.mu.
func (c *Client) putConversationLocked(cv wire.Conversation) {
	if _, held := c.j.conversations[cv.ID]; held && c.cfg.Faults.KeepHeldConversation {
		return
	}
	c.j.conversations[cv.ID] = cv
}

// onReceipt is a live `receipt`, under CANT-35 ruling 4 → B. One naming this
// device's own user is a trigger, and `first_unread_seq` changes only when the
// page it pulls lands, so there is one derivation of the marker — the
// server's. One naming anybody else is a no-op for the store: this client holds
// no per-member mark to move, and `read_by` arrives on the re-emitted `message`
// frames (CANT-92). A credential with no UserID — a test's hand-built pair —
// knows no self, and every receipt is then a no-op.
func (c *Client) onReceipt(r wire.ServerReceipt) {
	if self := c.credential().UserID; self != "" && r.UserID == self {
		c.trigger()
	}
}

// applyPage lands one page atomically: messages, conversations and users,
// then the cursor, which only ever moves forward (obligations 1 and 2). It
// returns false when the page was requested before a wipe, or after a kill.
func (c *Client) applyPage(p wire.SyncResponse, epoch int) bool {
	c.j.mu.Lock()
	defer c.j.mu.Unlock()
	if c.killed.Load() || c.j.wipes != epoch {
		return false
	}
	for _, m := range p.Messages {
		c.recordLocked(m)
	}
	for _, cv := range p.Conversations {
		c.putConversationLocked(cv)
	}
	for _, u := range p.Users {
		c.j.users[u.ID] = u
	}
	if !c.j.hasCursor || p.LogSeq > c.j.cursor {
		c.j.cursor = p.LogSeq
	}
	c.j.hasCursor = true
	return true
}

// recordLocked holds a message. THE DEDUPE KEY IS THE ID: an id not yet held
// is counted, and a later record for a held id replaces it without a count —
// a CANT-92 re-emission is exactly that.
func (c *Client) recordLocked(m wire.Message) {
	if c.cfg.Faults.DedupeByLogSeq {
		if c.j.hasCursor && m.LogSeq <= c.j.cursor {
			return
		}
		c.j.messages[m.ID] = m
		c.j.counted = append(c.j.counted, m.ID)
		return
	}
	if _, held := c.j.messages[m.ID]; !held {
		c.j.counted = append(c.j.counted, m.ID)
	}
	c.j.messages[m.ID] = m
}

// --- catch-up ----------------------------------------------------------------

func (c *Client) pending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen != c.doneGen
}

// catchUpLoop runs catch-up whenever a trigger is outstanding, retrying a
// failed one with backoff — or at once, on a new trigger.
func (c *Client) catchUpLoop(ctx context.Context) {
	backoff := c.backoffMin
	for {
		if !c.pending() {
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
			}
			continue
		}
		// CANT-129: ONE /sync PER REFRESH HOLD, AND THIS LOOP OWNS IT. While
		// Catenary's own 401 has refused the access token, every trigger —
		// `ready`, `resync_required`, CatchUp, and the dial's own pull — waits
		// here rather than retrying at once, until the hold counted from
		// `last_sent_at` has elapsed or the pair has changed. What goes out then
		// is one ordinary page request, and its 401 is what reopens CANT-127's
		// gate and drives the reactive refresh: withhold it and a client with no
		// socket never refreshes again.
		//
		// THERE IS ALWAYS A CATCH-UP PENDING WHILE A TOKEN IS REFUSED, which is
		// what makes this the right owner: the mark is set inside a catch-up, by
		// the 401 that made that catch-up fail, so the trigger it was serving is
		// still outstanding and this loop is still the one thing waiting on it.
		if !c.waitWhileRefused(ctx, withheldSync) {
			return
		}
		err := c.catchUp(ctx)
		if err == nil {
			backoff = c.backoffMin
			continue
		}
		if ctx.Err() != nil || c.killed.Load() {
			return
		}
		c.mu.Lock()
		c.stats.SyncErrors++
		c.mu.Unlock()
		c.log.Debug("catch-up failed; retrying", "error", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			// A new trigger retries at once: a reconnect's /sync goes out
			// beside its upgrade, not a backoff later.
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, c.backoffMax)
	}
}

// catchUp pages until obligation 3 says it is done: a has_more:false page
// whose request was issued after the most recent trigger.
func (c *Client) catchUp(ctx context.Context) error {
	c.mu.Lock()
	c.inPass = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.inPass = false
		c.mu.Unlock()
	}()
	next := int64(-1) // -1: start from the cursor
	for {
		c.mu.Lock()
		issued := c.gen
		from0 := c.from0 && next < 0
		if from0 {
			c.from0 = false
		}
		c.mu.Unlock()

		c.j.mu.Lock()
		epoch := c.j.wipes
		after := next
		if after < 0 {
			after = c.j.cursor
		}
		c.j.mu.Unlock()
		if from0 {
			after = 0
		}

		page, err := c.fetch(ctx, after)
		if err != nil {
			return err
		}
		applied := c.applyPage(page, epoch)

		c.mu.Lock()
		c.stats.Pages++
		done := false
		switch {
		case !applied:
			next = -1 // a wipe intervened: start again from the new cursor
		case page.HasMore:
			next = page.LogSeq
		case issued == c.gen || c.cfg.Faults.EndCatchUpEarly:
			c.doneGen = c.gen
			done = true
		default:
			next = -1 // a trigger arrived after this request: ask again
		}
		c.mu.Unlock()
		c.notify()
		if done || c.killed.Load() {
			return nil
		}
	}
}

// fetch is one GET /sync — and, when Catenary refuses the pair it carried, one
// refresh and ONE retry (CANT-124, record §1's reactive half).
//
// ONCE, NOT A LOOP. A second 401 on a pair that was just minted is not
// staleness and another refresh will not cure it; it goes back to catch-up's
// own backoff as the failure it is. This is the path that makes REST work on
// a live socket: the session was authorized once at accept and outlives its
// access token (CANT-28 ruling 2), so a catch-up an hour into a socket's life
// always meets an expired token, and the socket itself must not notice.
func (c *Client) fetch(ctx context.Context, after int64) (wire.SyncResponse, error) {
	used := c.credential()
	page, err := c.fetchWith(ctx, after, used)
	if !errors.Is(err, errUnauthorized) || !c.cfg.Refresh {
		return page, err
	}
	if rerr := c.refreshAfter401(ctx, used); rerr != nil {
		// A HELD REFRESH HANDS BACK THE 401 IT ALREADY HAD, WITHOUT THE RETRY
		// (CANT-127). Re-sending /sync now would carry the same expired pair to
		// the same answer — a second Catenary 401 per catch-up attempt, which is
		// a request this bound exists to remove. Catch-up's own backoff carries
		// on from here, as it does for any failed page.
		if errors.Is(rerr, errRefreshHeld) {
			return wire.SyncResponse{}, err
		}
		return wire.SyncResponse{}, fmt.Errorf("%w; then %w", err, rerr)
	}
	return c.fetchWith(ctx, after, c.credential())
}

// fetchWith is one GET /sync carrying cred, decoded by the generated
// validating decoder's client side.
func (c *Client) fetchWith(ctx context.Context, after int64, cred Credential) (wire.SyncResponse, error) {
	c.mu.Lock()
	if c.connecting {
		c.stats.SyncsBeforeReady++
	}
	c.mu.Unlock()

	q := url.Values{"after": {strconv.FormatInt(after, 10)}}
	if c.cfg.SyncLimit > 0 {
		q.Set("limit", strconv.Itoa(c.cfg.SyncLimit))
	}
	rctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, c.httpBase+"/sync?"+q.Encode(), nil)
	if err != nil {
		return wire.SyncResponse{}, fmt.Errorf("client: sync: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
	// ADDED, NOT SET: Authorization above is the request's own credential,
	// and ExtraHeaders (CANT-109) is a separate, additive set — Cloudflare
	// Access's two headers sit beside it, never replacing it.
	for k, vs := range c.cfg.ExtraHeaders {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return wire.SyncResponse{}, fmt.Errorf("client: sync: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSyncBody))
	if err != nil {
		return wire.SyncResponse{}, fmt.Errorf("client: sync: read: %w", err)
	}
	if isCatenaryUnauthorized(resp.StatusCode, body) {
		// CATENARY'S OWN 401 IS CATENARY ANSWERING (CANT-127's gate), which is
		// why the reactive half passes the gate by construction. A 401 from a hop
		// in front does not carry that body and falls through to the status
		// branch below, where nothing is marked.
		c.markAnswered()
		// AND IT IS THE ONE SITE THAT MARKS A TOKEN REFUSED (CANT-129). The
		// token this request carried, not the one held now — a refresh may have
		// rotated the pair while it was in flight, and what was refused is what
		// went out. Nothing else marks: not the upgrade's status, not a hop's
		// 401, not a 5xx, not a network error, and not the device clock.
		c.markRefused(cred.AccessToken)
		return wire.SyncResponse{}, fmt.Errorf("client: sync: %w", errUnauthorized)
	}
	if resp.StatusCode != http.StatusOK {
		if len(body) > 256 {
			body = body[:256]
		}
		return wire.SyncResponse{}, fmt.Errorf("client: sync: %s: %s", resp.Status, body)
	}
	// AS A CLIENT (CANT-177). A page the strict decoder refuses for a value a
	// later server adds is refused on every retry, and catch-up never passes it.
	page, err := decodeResponse[wire.SyncResponse](c.cfg.Faults, "SyncResponse", body)
	if err != nil {
		return wire.SyncResponse{}, fmt.Errorf("client: sync: decode: %w", err)
	}
	// A PAGE THE GENERATED DECODER ACCEPTED, and not merely a 200: a captive
	// portal's interception page is a 200 and is not an answer from Catenary.
	c.markAnswered()
	return page, nil
}
