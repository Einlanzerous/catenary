// Command catenary is Catenary's single static binary.
//
// CANT-17 ships `version` and `serve` with the two probes; CANT-13 adds
// `migrate` and the store behind them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/magos/catenary/internal/api"
	"github.com/magos/catenary/internal/config"
	"github.com/magos/catenary/internal/hub"
	"github.com/magos/catenary/internal/media"
	"github.com/magos/catenary/internal/provision"
	"github.com/magos/catenary/internal/push"
	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/webui"
	"github.com/magos/catenary/internal/wire"
	"github.com/magos/catenary/internal/wireview"
)

// version is stamped at build time with -ldflags "-X main.version=...".
//
// It defaults to EMPTY, not to "dev": an -X flag passed with an empty value
// overwrites whatever default is written here, so the fallback has to live in
// code rather than in the variable. buildVersion() is the only reader.
var version = ""

// commit is the full 40-char git SHA, stamped the same way and reported by
// /healthz as `sha`, so what is deployed can be compared to what was meant.
var commit = ""

// dbConnectBudget is how long boot waits for Postgres. Generous, because the
// shared container restarting is an ordinary event and crash-looping through
// it severs every open WebSocket on every retry.
const dbConnectBudget = 60 * time.Second

func buildVersion() string {
	if version == "" {
		return "dev"
	}
	return version
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "catenary: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return errors.New("no subcommand given")
	}

	switch args[0] {
	case "version":
		fmt.Println(buildVersion())
		if commit != "" {
			fmt.Println(commit)
		}
		return nil
	case "serve":
		return runServe(args[1:])
	case "migrate":
		return runMigrate(args[1:])
	case "bot":
		return runBot(args[1:])
	case "user":
		return runUser(args[1:])
	case "push":
		return runPush(args[1:])
	case "-h", "--help", "help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func usage() { fmt.Fprint(os.Stderr, usageText()) }

// usageText is the help text, and the only documentation of the environment
// surface. Split out from usage() so a test can assert it names every variable
// config.Load reads — env-only configuration is documented or it is folklore.
func usageText() string {
	return fmt.Sprintf(`catenary — self-hosted chat for a small trusted group

usage:
  catenary serve            run the HTTP and WebSocket server
  catenary migrate up       apply pending migrations
  catenary migrate down [n] roll back the n newest (default 1; 0 = all; negative refused)
  catenary migrate status   list applied versions
  catenary version          print the build version and commit

  catenary bot create <handle> [name]  create a service account, print its token
  catenary bot token <handle>          mint a fresh token for an existing bot
  catenary bot list                    list service accounts and live credentials
  catenary bot revoke <handle>         revoke every live token a bot holds

  catenary user set-email <handle> <email>  give an existing email-less person an email

  catenary push test <handle>          send a wake to every device a person registered

Migrations are embedded and applied automatically on serve. The subcommand
exists for the cases where that is the wrong moment: a rollback, and looking.

A bot token is printed ONCE, to stdout, and cannot be recovered afterwards;
everything else the bot subcommand prints goes to stderr, so the redirect
  catenary bot create argosy > token
captures the credential and nothing else.

configuration is env-only, CATENARY_-prefixed. There are no config files.

  CATENARY_DATABASE_URL    pgx DSN (falls back to DATABASE_URL). Required.
  CATENARY_PORT            listen port. Default 4012.
  CATENARY_LOG_LEVEL       debug | info | warn | error. Default info.
  CATENARY_LOG_FORMAT      json | text. Default json.
  CATENARY_SHUTDOWN_GRACE  how long in-flight work has on SIGTERM. Default 20s.
  CATENARY_MAX_MESSAGE_BYTES  UTF-8 byte bound on a message body. Default 16384.
  CATENARY_MAX_ATTACHMENTS    how many attachments one send may carry. Default 16, at most %d.
  CATENARY_MEDIA_DIR          directory uploaded media lives in. Unset: no upload route, attachments refused.
  CATENARY_MEDIA_URL_KEYS     "1=<hex>,2=<hex>", at least 32 bytes each; the last signs. Required with CATENARY_MEDIA_DIR.
  CATENARY_MAX_IMAGE_BYTES    byte cap on an image upload. Default 16 MiB.
  CATENARY_MAX_VOICE_BYTES    byte cap on a voice upload. Default 8 MiB.
  CATENARY_LINK_PREVIEWS      true: serve POST /link-previews, which fetches pages for members. Default off; needs CATENARY_MEDIA_DIR.
                              See deploy/README.md before enabling. Its bounds are all optional:
  CATENARY_LINKPREVIEW_CONCURRENCY          fetches in flight server-wide. Default 4.
  CATENARY_LINKPREVIEW_RATE_PER_MINUTE      per account. Default 10.
  CATENARY_LINKPREVIEW_BURST                per account. Default 5.
  CATENARY_LINKPREVIEW_CACHE_TTL            how long a card is remembered. Default 15m.
  CATENARY_LINKPREVIEW_NEGATIVE_CACHE_TTL   how long a failure is remembered. Default 5m.
  CATENARY_LINKPREVIEW_CONNECT_TIMEOUT      per socket. Default 3s.
  CATENARY_LINKPREVIEW_PAGE_TIMEOUT         the whole page fetch. Default 6s.
  CATENARY_LINKPREVIEW_IMAGE_TIMEOUT        the whole image fetch. Default 4s.
  CATENARY_LINKPREVIEW_TOTAL_TIMEOUT        the whole request. Default 10s.
  CATENARY_LINKPREVIEW_MAX_PAGE_BYTES       page bytes after decompression. Default 2 MiB.
  CATENARY_LINKPREVIEW_MAX_IMAGE_BYTES      card image bytes. Default 5 MiB.
  CATENARY_LINKPREVIEW_MAX_REDIRECTS        redirects followed. Default 3.
  CATENARY_HEARTBEAT_INTERVAL_SEC  how often ready tells the client to ping. Default 35, 5-90.
  CATENARY_MISSED_PONG_LIMIT       missed pings before severance, both ends. Default 2, at least 1.
  CATENARY_ENROLL_ORIGIN           https://host[:port] a new device can reach. Set: a signed-in person can
                                   add a device (POST /devices/enrollment). Unset: no such route.

The provisioning surface (CANT-131) is a SECOND listener, off the router, which
Purser's connector calls to create, look up and deactivate accounts. Both of its
variables or neither: one without the other refuses to boot, and with neither set
there is no second listener and no such route anywhere in the process.

  CATENARY_PROVISION_ADDR   listen address for it, e.g. :4013. Never published to
                            the host and never behind a Traefik router — it is
                            exposed on construct_net alone. See deploy/README.md.
  CATENARY_PROVISION_TOKEN  the service credential, presented as
                            Authorization: Bearer. At least %d bytes, generated in
                            Signet. It can obtain an enrollment token for any
                            person in the service, which is a device enrolled as
                            them, so it is the most powerful credential here.

Push (CANT-51) is off unless this is set:
  CATENARY_FCM_SERVICE_ACCOUNT  the Firebase service-account JSON, base64. A secret, from Signet.
                                Set: PUT/DELETE /push-token exist and wakes are sent.
`, store.MaxAttachmentsCeiling, config.MinProvisionTokenBytes)
}

// serveSync reads one page and maps it, which is the whole of GET /sync's body.
//
// It lives at the composition root rather than in either package because it is
// the only place that legitimately knows about both: the store returns rows and
// wireview turns rows into wire types, and neither should import the other's
// transport concerns.
//
// serveSync uses the identity deriver mediaURL and is what the tests call; the
// running process goes through serveSyncWith with setup()'s `derive`, the one
// function /sync, the hub and REST share.
func serveSync(ctx context.Context, st *store.Store, viewer uuid.UUID, after int64, limit int) (wire.SyncResponse, error) {
	return serveSyncWith(ctx, st, viewer, after, limit, mediaURL)
}

// serveSyncWith is serveSync with the deriver setup() chose, so /sync, the hub
// and REST all take the SAME function (CANT-84).
func serveSyncWith(ctx context.Context, st *store.Store, viewer uuid.UUID, after int64, limit int, derive func(string) string) (wire.SyncResponse, error) {
	page, err := st.Sync(ctx, viewer, after, limit)
	if err != nil {
		return wire.SyncResponse{}, err
	}
	// NO READ-STATE MAP HERE ANY MORE. This used to reconstruct read_seq from
	// first_unread_seq and hand it to the mapper — an inversion that is lossy
	// in exactly the case the derivation exists for, since first_unread_seq
	// skips the reader's own messages. wireview.Sync takes it off the page's
	// own conversation rows now, so there is nothing left for this function to
	// get wrong. CANT-26.
	return wireview.Sync(page, wireview.SyncViewer{
		UserID:   viewer,
		MediaURL: derive,
	}, store.ServerTime().Format(wireview.TimeLayout)), nil
}

// mediaURL is the identity deriver: it hands back the storage key. It is what a
// process with no CATENARY_MEDIA_DIR runs, and what serveSync's tests use.
//
// WITH A MEDIA DIRECTORY THE DERIVER IS setup()'s `derive` (CANT-311), the
// signed URL CANT-47 chose, and that one function is handed to /sync, the hub
// and REST. Two derivers anywhere would be the one way the socket's Message and
// REST's could differ (CANT-84).
func mediaURL(storageKey string) string { return storageKey }

// sessionConn adapts *api.Session to hub.Conn. The session's UserID and
// DeviceID are exported FIELDS, and Go refuses a method of the same name on
// the same type, so the accessors live here — at the one place that knows
// both types — rather than on the session.
type sessionConn struct{ s *api.Session }

func (c sessionConn) SessionID() uuid.UUID { return c.s.ID }
func (c sessionConn) UserID() uuid.UUID    { return c.s.UserID }
func (c sessionConn) DeviceID() uuid.UUID  { return c.s.DeviceID }
func (c sessionConn) Send(ctx context.Context, f wire.ServerFrame) error {
	return c.s.Send(ctx, f)
}
func (c sessionConn) Close(status websocket.StatusCode, reason string) error {
	return c.s.Close(status, reason)
}
func (c sessionConn) CloseNow() error { return c.s.CloseNow() }

// deps is what setup() produces: everything the process needs to serve, built
// once and owned by runServe.
type deps struct {
	cfg    config.Config
	logger *slog.Logger
	store  *store.Store
	router http.Handler

	// hub and listener exist exactly when store does. setup constructs the
	// listener and does not run it: serve runs it, and so does a test, on a
	// context it owns.
	hub      *hub.Hub
	listener *store.Listener[store.NotifyPayload]

	// revocations is the SECOND listener, on its own channel and its own
	// payload (CANT-28 ruling 7, CANT-30). Two channels rather than one
	// discriminated shape, because a revocation and a message decode
	// DIFFERENTLY on a parse failure rather than erroring — notify.go carries
	// the whole argument. Run and stopped exactly as `listener` is.
	revocations *store.Listener[store.RevocationPayload]

	// push sends the wakes for new messages (CANT-52), or nil when push is off.
	// Fed by listener, run and stopped with it.
	push *push.Dispatcher

	// provision is CANT-131's provisioning surface, or NIL when the process was
	// given no credential for it — which is the ordinary case and the safe one.
	//
	// A SECOND HANDLER, NOT SECOND ROUTES (ruling 1). It never reaches
	// api.NewRouter, so `/accounts` does not exist on the routed listener, and
	// serve runs it on its own net.Listener with its own http.Server. It is nil
	// unless BOTH variables are set and there is a store behind them, which is
	// api.Deps' own safe-absence convention: a route that does not exist beats a
	// route backed by nothing, and it matters more here than anywhere else in
	// this file, because the thing behind this one mints credentials.
	provision http.Handler

	// web is the client the routed listener serves, or nil when this binary
	// was built without one (CANT-241). Kept here so the second-port test can
	// name every path the routed listener serves and the provisioning one
	// must not; it is handed to api.NewRouter and to nothing else.
	web *webui.Bundle
}

// webClient is where setup() gets the client: the tree compiled into this
// binary. A variable so cmd/catenary's boot-line test can hand setup() each
// state; nothing in a running process reassigns it.
var webClient = webui.Embedded

// setup is the composition root. Every dependency is constructed here and
// passed down; nothing below reaches for a global or reads the environment
// again. That is what makes the wiring readable in one screen and testable
// without a process.
//
// st may be nil, which is what the composition-root test uses: the router is
// buildable without a database, and /readyz reports ready rather than lying
// about a dependency that was never wired.
func setup(cfg config.Config, logger *slog.Logger, st *store.Store) deps {
	// CANT-311: the one deriver every transport shares. Identity until a media
	// directory is configured, then the signed URL.
	derive := mediaURL
	var mediaSigner *media.Signer
	var mediaStore media.Store
	var mediaInfo api.MediaInfoFunc
	// CANT-309: the media store, the upload route's seam, and THE ONE LINE OF
	// WIRING CANT-85 said this owed. store.New defaults to RefuseUploads, which
	// refuses every attachment; forgetting WithUploadResolver does not fail to
	// compile, it fails in production at the first photo. It is HERE, in the
	// composition root and off the same condition as the media store, so a test
	// that goes through setup() exercises the wiring and not only the resolver.
	//
	// No CATENARY_MEDIA_DIR means no media store, no route and the refusing
	// resolver: a deployment that predates SERV-244 keeps booting.
	var uploadFn api.UploadFunc
	var linkPreviewFn api.LinkPreviewFunc
	var uploadCaps map[string]int64
	if st != nil && cfg.MediaDir != "" {
		ms, err := media.NewLocal(cfg.MediaDir)
		if err != nil {
			// runServe has already proved the directory with this same call,
			// so reaching this is a directory that went away between the two.
			panic("CATENARY_MEDIA_DIR cannot be used: " + err.Error())
		}
		st = st.WithUploadResolver(store.PostgresUploads{})
		signer, err := media.ParseKeys(cfg.MediaURLKeys)
		if err != nil {
			// config.Load has already refused this; reaching it means a Config
			// built by hand without the keys.
			panic(err.Error())
		}
		mediaSigner, mediaStore, derive = signer, ms, signer.URL
		mediaInfo = func(ctx context.Context, key string) (api.MediaInfo, bool, error) {
			kind, thumb, found, err := st.UploadByStorageKey(ctx, key)
			return api.MediaInfo{Kind: kind, ThumbKey: thumb}, found, err
		}
		uploadFn = func(ctx context.Context, uploader uuid.UUID, kind, filename string, body io.Reader, max int64) (uuid.UUID, error) {
			if kind == "image" {
				return ingestImageUpload(ctx, ms, st, uploader, filename, body)
			}
			key, n, err := ms.Put(ctx, body, max)
			if err != nil {
				return uuid.Nil, err
			}
			return st.CreateUpload(ctx, store.NewUpload{Uploader: uploader, Kind: kind, StorageKey: key, Bytes: n})
		}
		voiceMax := int64(cfg.MaxVoiceBytes)
		if voiceMax == 0 {
			voiceMax = config.DefaultMaxVoiceBytes
		}
		imageMax := int64(cfg.MaxImageBytes)
		if imageMax == 0 {
			imageMax = config.DefaultMaxImageBytes
		}
		uploadCaps = map[string]int64{"voice": voiceMax, "image": imageMax}

		// CANT-322: link previews. OFF BY DEFAULT, and off means the service is
		// never built: no route, no fetcher, nothing that could open a socket.
		// Wired here, beside the media store, because a card's image is a blob and
		// its handle is resolved by the resolver installed above.
		if cfg.LinkPreviews.Enabled {
			linkPreviewFn = newLinkService(cfg.LinkPreviews, logger, ms, st, derive).Preview
		}
	}

	var db api.Pinger
	if st != nil {
		db = st
	}
	// CANT-20 left this comment saying CallerID was deliberately unwired —
	// "turns on the moment authentication does". CANT-28 is that moment, so all
	// three now hang off the same condition: a store.
	//
	// GET /sync IS REGISTERED IN A REAL PROCESS FOR THE FIRST TIME HERE. Not
	// behind a header that would quietly have become the auth scheme, which is
	// what CANT-20 refused to ship: behind store.Authenticate, the one seam
	// where an unresolvable credential, an expired one, a revoked device and a
	// deactivated account are all refused.
	var syncFn func(context.Context, uuid.UUID, int64, int) (wire.SyncResponse, error)
	var callerID func(*http.Request) (uuid.UUID, bool)
	var enrollFn func(context.Context, string, string) (store.Enrollment, error)
	// CANT-97: the rotating exchange. Off the same condition as the rest — a
	// store — because it resolves the device from the token it is handed.
	var refreshFn func(context.Context, string, string) (store.Rotated, error)
	// CANT-117: the self-service device surface. Scoped by the caller's own id,
	// which is why the revoke seam is RevokeOwnDevice and not RevokeDevice.
	var devicesFn func(context.Context, uuid.UUID) ([]store.DeviceRow, error)
	var revokeOwnDeviceFn func(context.Context, uuid.UUID, uuid.UUID) (bool, error)
	var updateOwnDeviceFn func(context.Context, uuid.UUID, uuid.UUID, store.DevicePatch) (bool, error)
	var revokeOtherDevicesFn func(context.Context, uuid.UUID, uuid.UUID) (int64, error)
	// CANT-428: "add a device" is off unless an enrollment origin is configured.
	var mintEnrollmentFn func(context.Context, store.Caller) (store.IssuedToken, error)
	// CANT-22: the socket's three seams, all off the same condition. The
	// upgrade calls the SAME Authenticate the REST adapter above calls — one
	// seam, two transports, so a revoked device is refused at both doors by
	// one query.
	var authenticateFn func(context.Context, string) (store.Caller, error)
	var helloFn func(context.Context, store.HelloRequest) (store.HelloResult, error)
	var sendFn func(context.Context, store.NewMessage) (store.Sent, error)
	// CANT-75: the two REST routes' own seams. callerFn answers "who is
	// asking, in full" — callerID below is now built from it, rather than
	// each running its own bearer/Authenticate pair, so there is one place
	// that resolves the header into a caller and two views onto the result.
	var callerFn func(*http.Request) (store.Caller, bool)
	var messageForFanoutFn func(context.Context, uuid.UUID, int64) (store.FanoutMessage, error)
	var findOrCreateDirectFn func(context.Context, uuid.UUID, string) (store.ConversationRow, error)
	var createGroupFn func(context.Context, uuid.UUID, string, []string, *uuid.UUID) (store.ConversationRow, bool, error)
	var rosterFn func(context.Context, uuid.UUID) ([]store.RosterRow, error)

	// CANT-51: push is off unless a service account is configured.
	var setPushTokenFn func(context.Context, uuid.UUID, uuid.UUID, string) (bool, error)
	var clearPushTokenFn func(context.Context, uuid.UUID, uuid.UUID) error
	var setMutedFn func(context.Context, uuid.UUID, uuid.UUID, bool) error
	var findOrCreateSelfFn func(context.Context, uuid.UUID) (store.ConversationRow, error)
	var maxFrameBytes int64
	var attachFn func(*api.Session) func()
	var handleFn func(context.Context, *api.Session, wire.ClientFrame)
	var h *hub.Hub
	var listener *store.Listener[store.NotifyPayload]
	var pusher *push.Dispatcher
	var revocations *store.Listener[store.RevocationPayload]
	if st != nil {
		syncFn = func(ctx context.Context, viewer uuid.UUID, after int64, limit int) (wire.SyncResponse, error) {
			return serveSyncWith(ctx, st, viewer, after, limit, derive)
		}
		callerFn = func(r *http.Request) (store.Caller, bool) {
			caller, err := st.Authenticate(r.Context(), bearer(r))
			if err != nil {
				return store.Caller{}, false
			}
			return caller, true
		}
		callerID = func(r *http.Request) (uuid.UUID, bool) {
			caller, ok := callerFn(r)
			if !ok {
				return uuid.Nil, false
			}
			return caller.UserID, true
		}
		enrollFn = st.RedeemEnrollment
		refreshFn = st.RotateRefreshProposing
		devicesFn = st.DevicesFor
		revokeOwnDeviceFn = st.RevokeOwnDevice
		updateOwnDeviceFn = st.UpdateOwnDevice
		revokeOtherDevicesFn = st.RevokeOtherDevices
		authenticateFn = st.Authenticate
		helloFn = st.Hello
		sendFn = st.SendMessage
		messageForFanoutFn = st.MessageForFanout
		findOrCreateDirectFn = st.FindOrCreateDirect
		rosterFn = st.Roster
		createGroupFn = st.CreateGroup

		findOrCreateSelfFn = st.FindOrCreateSelf
		setMutedFn = st.SetMuted
		if cfg.EnrollOrigin != "" {
			mintEnrollmentFn = st.MintDeviceEnrollment
			logger.Info("device enrollment enabled", "origin", cfg.EnrollOrigin)
		}
		if cfg.FCMServiceAccount != "" {
			setPushTokenFn = st.SetPushToken
			clearPushTokenFn = st.ClearPushToken
			logger.Info("push enabled")
		}
		// The frame bound follows the message bound, MULTIPLICATIVELY. The
		// store bounds the UTF-8 bytes of `text`; the socket sees that text
		// JSON-encoded, and encoding is not free: a control character
		// becomes `\u00XX`, six bytes for one, and no encoder in any of the
		// three clients does worse. So a message the store would accept
		// occupies at most six times its text on the wire, and the 64 KiB
		// on top covers the ids, the reply reference and the JSON around
		// them. The two must hold together: a frame refused here is severed
		// with 1009 before the store can answer `message_too_large`, and a
		// client whose outbox retries it is a client in a reconnect loop.
		//
		// REST SHARES THIS BOUND (CANT-75's review): a fixed constant on the
		// REST side, independent of this one, let an operator raise
		// CATENARY_MAX_MESSAGE_BYTES and have a message the store would have
		// accepted refused by the REST transport instead — the 400 would have
		// read as a client's JSON bug and been nothing of the kind. One
		// number, both transports.
		maxFrameBytes = 6*int64(st.Limits().MaxMessageBytes) + 64<<10

		// CANT-107: the hub, and the listener that feeds it. The hub's two
		// seams on the door are its own methods over the sessionConn
		// adapter; the listener carries message notifications and nothing
		// else (the revocation channel is CANT-30's to consume).
		h = hub.New(st, logger, derive)
		attachFn = func(s *api.Session) func() { return h.Attach(sessionConn{s}) }
		handleFn = func(ctx context.Context, s *api.Session, f wire.ClientFrame) {
			h.Handle(ctx, sessionConn{s}, f)
		}
		listener = &store.Listener[store.NotifyPayload]{
			DSN: cfg.DatabaseURL, Channel: store.NotifyChannel, Logger: logger,
			OnNotify: h.OnNotify, OnGap: h.OnGap,
		}
		// CANT-52: the same notification wakes the devices of whoever is not
		// looking. A receipt is not a message and wakes nobody.
		account, err := push.ParseAccount(cfg.FCMServiceAccount)
		switch {
		case cfg.FCMServiceAccount == "":
		case err != nil:
			// config.Load refuses this, so only a hand-built Config gets here.
			logger.Error("push is off: the service account does not parse", "error", err)
		default:
			endpoint := push.DefaultBaseURL
			if cfg.FCMEndpoint != "" {
				endpoint = cfg.FCMEndpoint
			}
			pusher = push.NewDispatcher(st, push.NewSenderAt(account, endpoint, nil), logger)
			listener.OnNotify = func(ctx context.Context, p store.NotifyPayload) {
				h.OnNotify(ctx, p)
				if !p.IsReceipt() {
					pusher.Message(p.ConversationID, p.Seq)
				}
			}
		}
		// CANT-30. Its own connection, as every Listener has: LISTEN registers
		// against a session, so two channels on one connection would share a
		// reconnect and a gap between two consumers whose gaps mean different
		// things — one resyncs from a cursor, and this one has no cursor to
		// resync from.
		revocations = &store.Listener[store.RevocationPayload]{
			DSN: cfg.DatabaseURL, Channel: store.RevocationChannel, Logger: logger,
			OnNotify: h.OnRevocation, OnGap: h.OnRevocationGap,
		}
	}

	// CANT-131's provisioning surface, and the gate is deliberately narrow: BOTH
	// variables set AND a store to serve from. config.Load has already refused
	// the half-configured cases and a token under the floor, so what this adds is
	// the store — a surface wired to nothing would answer 500 to a connector that
	// had been told the account was created.
	//
	// THE THREE SEAMS ARE THE STORE'S OWN FUNCTIONS, unwrapped. Nothing is
	// adapted here and there is nothing for this line to get wrong: the
	// predicates that decide who can be enrolled as whom live in CANT-130 and
	// CANT-134, are read there, and are reachable from here only through these
	// three names.
	// CANT-241: the web client, and the ONE line that says whether this
	// binary has it. Seventeen releases shipped with no client and no line
	// that could have said so; `docker logs catenary` now answers it.
	//
	// A LOAD ERROR PANICS rather than degrading to "absent". It means a client
	// IS embedded and cannot be served — a file outside the content-type table
	// or a name that is not a literal pattern — which is a defect in the build
	// that produced this binary, and verify.sh's real-bundle test exists to
	// catch it before any image does. Serving no client while the boot line
	// blamed the build would be the silent failure this ticket closes.
	web, err := webClient()
	if err != nil {
		panic("the embedded web client cannot be served: " + err.Error())
	}
	if web != nil {
		logger.Info("web client embedded", "files", web.Len())
	} else {
		logger.Warn("web client absent — GET / is a 404 on this binary")
	}

	var provisionHandler http.Handler
	if st != nil && cfg.ProvisioningEnabled() {
		provisionHandler = provision.New(provision.Deps{
			Logger:     logger,
			Token:      cfg.ProvisionToken,
			Ensure:     st.EnsurePerson,
			Lookup:     st.PersonByEmail,
			Deactivate: st.DeactivateUser,
		})
	}

	return deps{
		cfg:         cfg,
		logger:      logger,
		store:       st,
		hub:         h,
		listener:    listener,
		push:        pusher,
		revocations: revocations,
		provision:   provisionHandler,
		web:         web,
		router: api.NewRouter(api.Deps{
			Logger:   logger,
			DB:       db,
			Sync:     syncFn,
			CallerID: callerID,
			Enroll:   enrollFn,
			Refresh:  refreshFn,

			Devices:            devicesFn,
			RevokeOwnDevice:    revokeOwnDeviceFn,
			RevokeOtherDevices: revokeOtherDevicesFn,
			SetPushToken:       setPushTokenFn,
			SetMuted:           setMutedFn,
			ClearPushToken:     clearPushTokenFn,
			UpdateOwnDevice:    updateOwnDeviceFn,
			Version:            buildVersion(),
			Commit:             commit,

			Authenticate:  authenticateFn,
			Hello:         helloFn,
			Send:          sendFn,
			MaxFrameBytes: maxFrameBytes,
			Attach:        attachFn,
			Handle:        handleFn,

			// CANT-23: validated by heartbeatBoundsFrom in runServe before
			// setup ever runs. api.Deps merges zero with its own defaults,
			// the same convention MaxFrameBytes above already follows.
			HeartbeatIntervalSec: cfg.HeartbeatIntervalSec,
			MissedPongLimit:      cfg.MissedPongLimit,

			Caller:             callerFn,
			MessageForFanout:   messageForFanoutFn,
			FindOrCreateDirect: findOrCreateDirectFn,
			Roster:             rosterFn,
			CreateGroup:        createGroupFn,

			FindOrCreateSelf: findOrCreateSelfFn,
			Upload:           uploadFn,
			UploadCaps:       uploadCaps,
			LinkPreview:      linkPreviewFn,
			MediaSigner:      mediaSigner,
			MediaStore:       mediaStore,
			MediaInfo:        mediaInfo,
			MediaURL:         derive,
			MaxRESTBodyBytes: maxFrameBytes,

			// The routed listener only. provision.Deps never sees it, so
			// the second port serves none of the client.
			Web: web,

			// CANT-428. Both or no route.
			MintDeviceEnrollment: mintEnrollmentFn,
			EnrollOrigin:         cfg.EnrollOrigin,
		}),
	}
}

// bearer pulls the access token off a REST request.
//
// `Authorization: Bearer` AND NOT THE SUBPROTOCOL HEADER, and the two are not
// in tension. CANT-28 ruling 1 settles where the credential rides on the
// WEBSOCKET UPGRADE, where a browser can set exactly one header and it is not
// this one. REST has no such constraint in either client, so it uses the
// conventional header — and CANT-22's upgrade will read the same token out of
// `Sec-WebSocket-Protocol` and hand it to the same Authenticate.
//
// Nothing here reads a query parameter, and that is the decision rather than
// an omission: Traefik and Cloudflare log request lines, so a credential in
// one would be written into two access logs on every call.
func bearer(r *http.Request) string {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) < len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return h[len(prefix):]
}

// limitsFrom merges the two bound variables over the store's defaults and
// validates the result.
//
// Unset variables leave DefaultLimits alone, which is why config carries 0
// rather than a second copy of the numbers. Validation is store.Limits.Validate
// — the same check New panics on — so there is one ceiling and one place it is
// enforced (CANT-85). What this adds is the NAME: the store knows only a
// Limits field, and an operator needs the variable they set.
func limitsFrom(cfg config.Config) (store.Limits, error) {
	limits := store.DefaultLimits()
	if cfg.MaxMessageBytes > 0 {
		limits.MaxMessageBytes = cfg.MaxMessageBytes
	}
	if cfg.MaxAttachments > 0 {
		limits.MaxAttachments = cfg.MaxAttachments
	}
	if err := limits.Validate(); err != nil {
		var le *store.LimitError
		if errors.As(err, &le) {
			if name, ok := limitVariables[le.Field]; ok {
				return store.Limits{}, fmt.Errorf("config: %s: %w", name, err)
			}
		}
		return store.Limits{}, err
	}
	return limits, nil
}

// limitVariables names the environment variable behind each Limits field.
var limitVariables = map[string]string{
	"MaxMessageBytes": "CATENARY_MAX_MESSAGE_BYTES",
	"MaxAttachments":  "CATENARY_MAX_ATTACHMENTS",
}

// missedPongLimitCeiling bounds CATENARY_MISSED_PONG_LIMIT, which the wire
// schema itself leaves unbounded above (ServerReady.missed_pong_limit has no
// maximum). Unbounded is not survivable here: heartbeatWindow
// (internal/api/socket.go) multiplies it by up to 90 seconds in int64
// nanoseconds, and a limit north of roughly 10^8 overflows into a NEGATIVE
// duration — time.AfterFunc fires a negative
// duration at once, so every session would be severed with 4000 the instant
// `ready` goes out, silently, behind a green /readyz. 1000 is nowhere near
// that edge (90 s × 1001 is already a ~25-hour severance window, absurd on
// its own merits) and nowhere near any real deployment either; it exists
// purely so this function's own job — a value `ready` announces must be one
// this server can actually enforce — holds at the boundary too.
const missedPongLimitCeiling = 1000

// heartbeatBoundsFrom validates an operator's CATENARY_HEARTBEAT_INTERVAL_SEC
// / CATENARY_MISSED_PONG_LIMIT against the wire schema's own bounds on
// ServerReady (interval [5, 90], limit >= 1 — and missedPongLimitCeiling
// above, which the schema leaves to us) — CANT-23: a number `ready`
// announces has to be a number its own generated decoders would accept AND
// a number this server can actually enforce, and this is the one place
// either is checked, called before anything slow starts, the same way
// limitsFrom is the one place a send bound is.
//
// UNSET (ZERO) ALWAYS PASSES. config.Load's positiveInt has already floored
// a SET value at 1; api.Deps merges 0 with DefaultHeartbeatIntervalSec /
// DefaultMissedPongLimit itself, so there is nothing here for an unset
// variable to fail.
func heartbeatBoundsFrom(cfg config.Config) error {
	if v := cfg.HeartbeatIntervalSec; v != 0 && (v < 5 || v > 90) {
		return fmt.Errorf("config: CATENARY_HEARTBEAT_INTERVAL_SEC %d is outside the wire schema's bounds [5, 90]", v)
	}
	if v := cfg.MissedPongLimit; v != 0 && v < 1 {
		// Unreachable behind config.Load's positiveInt, which already floors
		// a set value at 1 — kept so a future change to that floor cannot
		// silently let `ready` announce a limit below the wire schema's own.
		return fmt.Errorf("config: CATENARY_MISSED_PONG_LIMIT %d must be at least 1", v)
	}
	if v := cfg.MissedPongLimit; v > missedPongLimitCeiling {
		return fmt.Errorf("config: CATENARY_MISSED_PONG_LIMIT %d is above %d, the most heartbeatWindow can enforce without overflowing", v, missedPongLimitCeiling)
	}
	return nil
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := cfg.Logger(os.Stdout)

	// The store is handed its bounds; it does not read the environment.
	// Validated HERE, before anything slow starts, so a bound out of range is a
	// startup error naming the variable rather than a panic out of store.New
	// after a sixty-second database wait.
	limits, err := limitsFrom(cfg)
	if err != nil {
		return err
	}
	if err := heartbeatBoundsFrom(cfg); err != nil {
		return err
	}
	// CANT-309: prove the media directory before anything slow starts, so a
	// read-only volume is a startup error naming the variable and not a 500 at
	// the first upload.
	if cfg.MediaDir != "" {
		if _, err := media.NewLocal(cfg.MediaDir); err != nil {
			return fmt.Errorf("config: CATENARY_MEDIA_DIR %q: %w", cfg.MediaDir, err)
		}
	}

	// Signals are trapped before anything slow starts. A SIGTERM arriving
	// during a migration or while waiting on a restarting Postgres would
	// otherwise kill the process outright, which on a slow boot is exactly
	// when a deploy sends one.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := store.ConnectWithRetry(ctx, cfg.DatabaseURL, dbConnectBudget)
	if err != nil {
		return err
	}
	defer pool.Close()

	// Applied on boot, in-process. Idempotent, so this is a no-op on every
	// restart after the first.
	if err := store.Migrate(ctx, pool); err != nil {
		return err
	}

	d := setup(cfg, logger, store.New(pool, limits, logger))

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}

	// CANT-131's SECOND LISTENER, opened here for the reason the first one is:
	// serve must be runnable by a test on a port the kernel chose, so the socket
	// is this function's and serve only runs and joins it.
	//
	// THE ERROR NAMES THE VARIABLE, because "bind: address already in use" with
	// two listeners in one process does not say which of them failed. The address
	// is echoed and the token never is.
	var provisionLn net.Listener
	if cfg.ProvisioningEnabled() {
		provisionLn, err = net.Listen("tcp", cfg.ProvisionAddr)
		if err != nil {
			return fmt.Errorf("serve: CATENARY_PROVISION_ADDR %q: %w", cfg.ProvisionAddr, err)
		}
	}
	return serve(ctx, d, ln, provisionLn)
}

// serve runs the process until ctx is cancelled, then drains it.
//
// SPLIT FROM runServe FOR ONE REASON: signal.NotifyContext cancels ctx on
// SIGTERM, and a test that cancels the same context proves the same shutdown
// path without sending a process signal. Everything that needs the world —
// config, signals, the pool — stays in runServe.
//
// THE DRAIN. http.Server.Shutdown does not track hijacked connections, so on
// its own every socket would die with the process by TCP reset. The hub
// holds the set, and closes each with 1001 so the client reconnects
// deliberately. The two run CONCURRENTLY under one grace deadline: Shutdown
// returns only when REST is quiet, and one slow request would otherwise hand
// the drain a deadline already spent — the outcome the drain exists to
// replace. The listener stops LAST, after both: stopped first, it would
// leave attached sessions with a healthy-looking socket and no delivery
// behind it for the length of the drain. An upgrade that races the listen
// socket closing attaches into a hub that has begun shutting down and is
// closed 1001 there.
//
// CANT-118's credential sweep rides the listener's own context and join, on
// the cheapest possible argument: it has no ordering claim on anything else
// here, so it costs nothing to stop it exactly when the two listeners stop.
//
// CANT-131'S PROVISIONING LISTENER IS A SECOND http.Server ON ITS OWN SOCKET,
// AND ITS ORDERING ARGUMENT IS THAT IT HAS NONE. It holds no WebSocket and no
// session, so nothing about when it stops can leave a client with a healthy
// socket and no delivery behind it — the reason the NOTIFY listener has to stop
// LAST — and nothing it serves is waited on by the hub's drain. So it shuts down
// CONCURRENTLY with the routed server, in the same WaitGroup and under the same
// grace deadline, and that is all the sequencing it needs. Two facts do follow
// from where it sits. It stops ACCEPTING at the top of the drain, so a
// provisioning call that arrives during a redeploy is refused at the socket
// rather than half-served. And AN OFFBOARD ALREADY IN FLIGHT NEVER RUNS AGAINST A
// CLOSED POOL — but not because the grace reaches it, which is what an earlier
// draft of this comment said and a review corrected. Shutdown stops accepting and
// waits for in-flight requests to finish; it does NOT cancel a handler's context
// (only the client connection dropping does), so when the grace expires with a
// `deactivate` still running, Shutdown returns the deadline error, this function
// returns it, and the transaction carries on to its own end. What protects it is
// runServe's deferred pool.Close(), which BLOCKS until every connection is
// returned — pgxpool documents exactly that — and which is the same protection
// every in-flight REST request on the routed server already has. Worth being
// precise about, because the WriteTimeout paragraph below reasons from it: the
// hazard both are about is a committed offboard whose response the connector never
// saw.
func serve(ctx context.Context, d deps, ln, provisionLn net.Listener) error {
	// BOTH OR NEITHER, ONE LAYER FURTHER DOWN. config.Load refuses the
	// half-configured environment and setup builds the handler only when both
	// variables are set, so reaching here with one of the two is a wiring mistake
	// in this file rather than an operator's. It is worth a loud refusal anyway,
	// because the two silent outcomes are a listener that accepts connections no
	// handler answers, and a provisioning handler that is never served at all —
	// and the second one is a deployment that believes it has a provisioning
	// surface and does not.
	if (d.provision == nil) != (provisionLn == nil) {
		return fmt.Errorf("serve: the provisioning surface is half-wired (handler: %t, listener: %t)",
			d.provision != nil, provisionLn != nil)
	}

	srv := &http.Server{
		Handler: d.router,

		// ReadHeaderTimeout only. A read or write deadline on the whole
		// request would sever the WebSocket upgrade E2 hangs off this same
		// server, and R1 measured sockets held for 1h20m on purpose.
		ReadHeaderTimeout: 10 * time.Second,
	}

	// THE PROVISIONING SERVER CAN CARRY THE DEADLINES THE ROUTED ONE CANNOT, and
	// that is one of the quieter benefits of ruling 1. Nothing here is upgraded to
	// a WebSocket and no request is long-lived, so a whole-request read deadline
	// and an idle deadline are both safe — where on the server above they would
	// sever E2's sockets.
	//
	// NO WriteTimeout, DELIBERATELY, and it is the one omission worth naming. The
	// bodies are a few hundred bytes, so a write deadline could only ever fire on
	// a wedged connection — and if it fired on the offboard it would cut the
	// response to a transaction that had already COMMITTED, which Purser would
	// read as a failed deprovision for an account that is in fact deactivated.
	// The read side is bounded, the body is bounded, and the shutdown grace bounds
	// the rest.
	var provisionSrv *http.Server
	if d.provision != nil {
		provisionSrv = &http.Server{
			Handler:           d.provision,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       60 * time.Second,

			// One email and one display name, with room for the headers around
			// them. net/http's own default is 1 MiB, which is 1 MiB this
			// listener has no use for.
			MaxHeaderBytes: 8 << 10,
		}
	}

	// The listener runs on its OWN context, not ctx: it must outlive the
	// signal by the length of the drain, and be cancelled by this function
	// rather than by the signal.
	listenerCtx, stopListener := context.WithCancel(context.Background())
	defer stopListener()
	listenerDone := make(chan struct{})
	if d.listener != nil {
		go func() {
			defer close(listenerDone)
			_ = d.listener.Run(listenerCtx)
		}()
	} else {
		close(listenerDone)
	}
	// CANT-52's wakes, on the listener's context: what is still queued when the
	// process stops is dropped, and the next launch syncs it.
	pushDone := make(chan struct{})
	if d.push != nil {
		go func() {
			defer close(pushDone)
			d.push.Run(listenerCtx)
		}()
	} else {
		close(pushDone)
	}
	// CANT-30's second listener, on the SAME context and the same terms. It
	// must outlive the signal by the length of the drain for the same reason
	// the first does, and more sharply: a revocation raised while sessions are
	// still being served is still a session that has to be severed, and the
	// drain is exactly when an operator is most likely to be revoking things.
	revocationsDone := make(chan struct{})
	if d.revocations != nil {
		go func() {
			defer close(revocationsDone)
			_ = d.revocations.Run(listenerCtx)
		}()
	} else {
		close(revocationsDone)
	}

	// CANT-118's credential sweep. A third loop on the same listenerCtx and
	// the same terms as the two above — d.store rather than a dedicated deps
	// field, because nothing else needs to reach it once it is running. It
	// holds no session and severs no socket, so there is no ordering
	// argument for it the way there is for the listener and the hub below;
	// it only has to stop, eventually, like everything else here.
	sweepDone := make(chan struct{})
	if d.store != nil {
		go func() {
			defer close(sweepDone)
			d.store.RunCredentialSweep(listenerCtx)
		}()
	} else {
		close(sweepDone)
	}

	// TWO SLOTS, because two servers can now fail to serve. Buffered so neither
	// goroutine blocks forever once this function has returned on the other's
	// error.
	errCh := make(chan error, 2)
	go func() {
		d.logger.Info("listening",
			"addr", ln.Addr().String(),
			"version", buildVersion(),
			"log_format", d.cfg.LogFormat,
		)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if provisionSrv != nil {
		go func() {
			// ITS OWN LINE, NAMING THE SURFACE. A second bare "listening" line
			// with a different port is how an operator concludes the service
			// listens twice for the same reason; this one says what is behind it,
			// and — because the port carries the most powerful credential in the
			// service — it is the line to look for when auditing what a deployed
			// process actually opened. The credential itself is never logged.
			d.logger.Info("listening on the provisioning surface",
				"addr", provisionLn.Addr().String(),
				"routes", "POST /accounts, GET /accounts, POST /accounts/{id}/deactivate",
			)
			if err := provisionSrv.Serve(provisionLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("provisioning listener: %w", err)
			}
		}()
	}

	select {
	case err := <-errCh:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	d.logger.Info("shutting down", "grace", d.cfg.ShutdownGrace)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), d.cfg.ShutdownGrace)
	defer cancel()

	var wg sync.WaitGroup
	var srvErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		srvErr = srv.Shutdown(shutdownCtx)
	}()
	// Concurrently, on the same grace, for the reason in this function's own
	// comment: no ordering claim, so nothing is bought by making it wait or by
	// making anything wait for it. Its error is kept apart from srvErr so a
	// reader of the failure knows which listener would not drain.
	var provisionErr error
	if provisionSrv != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			provisionErr = provisionSrv.Shutdown(shutdownCtx)
		}()
	}
	if d.hub != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A drain that timed out is logged by the hub; the sessions it
			// did not reach die with the process, as every session did
			// before there was a hub.
			_ = d.hub.Shutdown(shutdownCtx)
		}()
	}
	wg.Wait()

	stopListener()
	<-listenerDone
	<-revocationsDone
	<-pushDone
	<-sweepDone

	if srvErr != nil {
		return fmt.Errorf("shutdown: %w", srvErr)
	}
	if provisionErr != nil {
		return fmt.Errorf("shutdown: provisioning listener: %w", provisionErr)
	}
	d.logger.Info("stopped")
	return nil
}

// runMigrate is the manual half. `serve` migrates on boot, so `up` here is for
// running the schema forward without starting a server; `down` is the only way
// to go backwards and is deliberately not something boot can do by accident.
func runMigrate(args []string) error {
	if len(args) == 0 {
		return errors.New("migrate: expected up, down or status")
	}

	// THE ARGUMENTS ARE CHECKED BEFORE ANYTHING IS LOADED OR DIALLED, as bot's
	// are (CANT-413). `migrate up --help` once applied migrations, and `migrate
	// down -1` parsed as n = -1, which MigrateDown reads as "all": a sign typo
	// dropped every table, messages included. Rolling back everything stays an
	// explicit 0.
	switch args[0] {
	case "up", "down", "status":
	default:
		return fmt.Errorf("migrate: unknown action %q (want up, down or status)", args[0])
	}
	for _, a := range args[1:] {
		if !strings.HasPrefix(strings.TrimSpace(a), "-") {
			continue
		}
		if args[0] == "down" {
			if n, err := strconv.Atoi(strings.TrimSpace(a)); err == nil && n < 0 {
				return fmt.Errorf("migrate down: %d is negative; give a count of 1 or more, or 0 to roll back everything; nothing was rolled back", n)
			}
		}
		usage()
		if a == "-h" || a == "--help" {
			return nil
		}
		return fmt.Errorf("migrate %s: %q looks like a flag and this command takes none; nothing was changed", args[0], a)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := cfg.Logger(os.Stdout)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := store.ConnectWithRetry(ctx, cfg.DatabaseURL, dbConnectBudget)
	if err != nil {
		return err
	}
	defer pool.Close()

	switch args[0] {
	case "up":
		if err := store.Migrate(ctx, pool); err != nil {
			return err
		}
		logger.Info("migrations applied")
		return nil

	case "down":
		// Default 1, not all. `migrate down` with no argument is a thing
		// somebody types at 2am; rolling the whole schema back is not what
		// they meant, and 0003 down drops the log.
		n := 1
		if len(args) > 1 {
			n, err = strconv.Atoi(args[1])
			if err != nil {
				return fmt.Errorf("migrate down: %q is not a number", args[1])
			}
		}
		if err := store.MigrateDown(ctx, pool, n); err != nil {
			return err
		}
		logger.Info("migrations rolled back", "count", scope(n))
		return nil

	case "status":
		applied, err := store.AppliedVersions(ctx, pool)
		if err != nil {
			return err
		}
		if len(applied) == 0 {
			fmt.Println("no migrations applied")
			return nil
		}
		for _, v := range applied {
			fmt.Println(v)
		}
		return nil

	default:
		return fmt.Errorf("migrate: unknown action %q (want up, down or status)", args[0])
	}
}

func scope(n int) string {
	if n <= 0 {
		return "all"
	}
	return strconv.Itoa(n)
}
