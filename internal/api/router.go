// Package api is Catenary's HTTP and WebSocket surface. CANT-17 lands the two
// probes and the request log; the sync, auth and socket routes arrive with E2.
package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/media"
	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/webui"
	"github.com/magos/catenary/internal/wire"
	"github.com/magos/catenary/internal/wireview"
)

// Pinger is the readiness check's only dependency. An interface rather than a
// *pgxpool.Pool so /readyz needs no store, and so a test can
// hand it a database that fails on demand — the state /readyz exists to report
// is the one that is hardest to arrange with a real pool.
type Pinger interface {
	Ping(ctx context.Context) error
}

// readyTimeout bounds the readiness probe's database check. A probe that hangs
// is worse than one that fails: an orchestrator waiting on a response cannot
// tell "slow" from "wedged", and holds the instance in rotation either way.
const readyTimeout = 2 * time.Second

// Deps is what the router needs. Every field is optional except Logger, so the
// surface can be stood up before the things behind it exist.
type Deps struct {
	// Logger receives the request log. Required.
	Logger *slog.Logger

	// DB is pinged by /readyz. Nil reports ready — a build with no database
	// wired is a build that has nothing to be unready about, and CANT-13 is
	// what fills this in.
	//
	// SO WHILE THIS IS NIL, /readyz IS A SECOND ALWAYS-200 ROUTE. No state of
	// any database produces a 503 from it, because it never looks at one. The
	// 503 path below is real and tested, but until CANT-13 passes a store it is
	// reachable only from a test — which is worth saying out loud, because
	// "/readyz reports database health" is exactly the sort of claim that gets
	// made about a release where it is not yet true.
	DB Pinger

	// Version and Commit are stamped at build time and reported by /healthz,
	// so a deploy can be checked against what was meant to ship.
	Version string
	Commit  string

	// Sync serves GET /sync. Nil means the route is not registered at all.
	//
	// A function rather than the store, so this package still does not import
	// it: the handler's job is query parsing, status codes and encoding, and
	// all three are testable without a database. CANT-20 owns what is behind
	// it.
	Sync func(ctx context.Context, viewer uuid.UUID, after int64, limit int) (wire.SyncResponse, error)

	// CallerID answers "who is asking" for an authenticated route. Nil means
	// those routes are not registered.
	//
	// CANT-28 SUPPLIED THE IMPLEMENTATION, and it is one line over
	// store.Authenticate — the single seam where an unresolvable credential, an
	// expired one, a revoked device and a deactivated account are all refused.
	// A second answer to "who is asking", written in a handler, is the failure
	// this indirection exists to prevent.
	//
	// IT STAYS A FUNCTION AND STAYS OPTIONAL. While it is nil there is no GET
	// /sync at all — not a 401, not an empty page. A sync endpoint that cannot
	// identify its caller would serve one member's log to another, and the safe
	// absence is better than a placeholder that looks wired.
	CallerID func(r *http.Request) (uuid.UUID, bool)

	// Enroll serves POST /enroll. Nil means the route is not registered.
	//
	// THE ONE UNAUTHENTICATED CREDENTIAL-MINTING ROUTE THIS SERVICE HAS, which
	// is why it is separated from CallerID rather than riding on it: nothing
	// can identify the caller here, because the caller is a fresh install whose
	// only claim is the string it was given.
	Enroll func(ctx context.Context, token, deviceName string) (store.Enrollment, error)

	// Refresh serves POST /refresh. Nil means the route is not registered.
	//
	// THE SECOND ROUTE THAT TAKES A CREDENTIAL FROM AN UNIDENTIFIED CALLER, and
	// it is separate from CallerID for the same reason Enroll is: the caller
	// presenting a refresh token has no access token to be identified by, which
	// is the whole situation it is trying to get out of. store.RotateRefresh
	// resolves the device FROM the token — CANT-97.
	//
	// proposed is the client's proposed successor, or "" for none (CANT-125).
	// It has already passed the generated decoder's Token check by the time it
	// arrives here.
	Refresh func(ctx context.Context, token, proposed string) (store.Rotated, error)

	// Devices and RevokeOwnDevice are CANT-117's self-service surface. Both
	// take the caller's own user id and nothing from the request chooses it —
	// there is no user id in either path, query or body — so neither can be
	// pointed at another account.
	//
	// RevokeOwnDevice IS store.RevokeOwnDevice AND NEVER store.RevokeDevice.
	// The latter takes a device id alone and is the ADMINISTRATIVE revoke R6's
	// Deprovision needs; wiring it here would let anyone revoke a stranger's
	// phone with nothing but its id. The ownership predicate lives in the
	// store's WHERE clause, so this package decides nothing.
	Devices         func(ctx context.Context, viewer uuid.UUID) ([]store.DeviceRow, error)
	RevokeOwnDevice func(ctx context.Context, viewer, deviceID uuid.UUID) (bool, error)
	// UpdateOwnDevice is CANT-394's PATCH, scoped the same way.
	UpdateOwnDevice func(ctx context.Context, viewer, deviceID uuid.UUID, p store.DevicePatch) (bool, error)

	// RevokeOtherDevices serves POST /devices/revoke-others (CANT-395) —
	// store.RevokeOtherDevices. The account and the device to keep both come
	// from the credential (Deps.Caller), never from the request.
	RevokeOtherDevices func(ctx context.Context, viewer, keep uuid.UUID) (int64, error)

	// MintDeviceEnrollment serves POST /devices/enrollment (CANT-428) —
	// store.MintDeviceEnrollment, which takes the account and the device from
	// the Caller alone. EnrollOrigin is CATENARY_ENROLL_ORIGIN, the https
	// origin the returned link points at. The route is registered only with
	// both and Caller, so a process with no origin configured has no door
	// (POST answers the mux's 405, from the PATCH /devices/{id} pattern) and
	// GET /devices does not say can_add_device.
	MintDeviceEnrollment func(ctx context.Context, c store.Caller) (store.IssuedToken, error)
	EnrollOrigin         string

	// EnrollClock is the mint limiter's clock. Nil means time.Now; a test
	// supplies one to step through the refill.
	EnrollClock func() time.Time

	// SetPushToken and ClearPushToken serve PUT and DELETE /push-token
	// (CANT-51) — store.SetPushToken and store.ClearPushToken, scoped by the
	// calling credential's own user and device. Nil, which is every process with
	// no push configured, means the routes are not registered.
	SetPushToken   func(ctx context.Context, viewer, device uuid.UUID, token string) (bool, error)
	ClearPushToken func(ctx context.Context, viewer, device uuid.UUID) error

	// SetMuted serves PUT /conversations/{id}/mute (CANT-53) — store.SetMuted,
	// for the calling account only.
	SetMuted func(ctx context.Context, conversation, viewer uuid.UUID, muted bool) error

	// The socket. Authenticate, Hello and Send together register GET /ws; if
	// any is nil the route does not exist — the same safe absence as CallerID,
	// for the same reason. CANT-22.
	//
	// Authenticate resolves the access token the upgrade carries on
	// Sec-WebSocket-Protocol. It is store.Authenticate and not CallerID,
	// because the socket binds to a DEVICE and CallerID answers only who.
	Authenticate func(ctx context.Context, token string) (store.Caller, error)

	// Hello compares the hello's cursor to head and logs the one line CANT-24
	// asks for. Its Head becomes ready.log_seq.
	Hello func(ctx context.Context, req store.HelloRequest) (store.HelloResult, error)

	// Send is the `send` frame's write. store.SendMessage. CANT-75's REST send
	// calls the identical function — both ordinals, the dedup and the notify
	// are the same code path, and the transport is the only thing that
	// differs.
	Send func(ctx context.Context, m store.NewMessage) (store.Sent, error)

	// Caller answers "who is asking", in full — store.Store.Authenticate.
	//
	// NOT CallerID. CallerID answers only the account, which is enough for
	// GET /sync; POST /conversations/{id}/messages has to populate
	// NewMessage.SenderDeviceID exactly as the socket's handleSend does — nil
	// for a bot, set for a device — and a bare uuid.UUID cannot say which. Nil
	// means the two REST routes below are not registered, the same safe
	// absence as CallerID.
	Caller func(r *http.Request) (store.Caller, bool)

	// MessageForFanout loads one message with everything a per-viewer
	// wire.Message is built from — store.Store.MessageForFanout, the hub's own
	// read. POST /conversations/{id}/messages uses it to answer with the
	// IDENTICAL Message the hub broadcasts for the same row, rather than a
	// second assembly that could drift from it (CANT-75, CANT-84).
	MessageForFanout func(ctx context.Context, conv uuid.UUID, seq int64) (store.FanoutMessage, error)

	// FindOrCreateDirect serves POST /conversations/direct —
	// store.Store.FindOrCreateDirect.
	FindOrCreateDirect func(ctx context.Context, viewer uuid.UUID, handle string) (store.ConversationRow, error)

	// CreateGroup serves POST /conversations (CANT-268) —
	// store.Store.CreateGroup. created is false for a replayed request_id.
	CreateGroup func(ctx context.Context, creator uuid.UUID, name string, memberHandles []string, requestID *uuid.UUID) (c store.ConversationRow, created bool, err error)

	// Roster serves GET /users (CANT-267) — store.Store.Roster. Registered
	// only with Caller, so the safe absence is a route that does not exist.
	Roster func(ctx context.Context, viewer uuid.UUID) ([]store.RosterRow, error)

	// FindOrCreateSelf serves POST /conversations/self —
	// store.Store.FindOrCreateSelf (CANT-254). Nil means the route is not
	// registered, the same safe absence as FindOrCreateDirect.
	FindOrCreateSelf func(ctx context.Context, viewer uuid.UUID) (store.ConversationRow, error)

	// Upload serves POST /uploads (CANT-309) and UploadCaps says which kinds it
	// takes and each one's byte cap. The route is registered only with Upload,
	// CallerID and a non-empty UploadCaps — a process with no CATENARY_MEDIA_DIR
	// has none of them, and gets a route that does not exist rather than one
	// that accepts bytes it has nowhere to keep.
	//
	// A kind absent from UploadCaps is 415, which is how image uploads stay
	// refused until CANT-310's ingest exists: the map, not the handler, is the
	// list of what is accepted.
	Upload     UploadFunc
	UploadCaps map[string]int64

	// LinkPreview serves POST /link-previews (CANT-308). Registered only with
	// CallerID, so a process that has not switched previews on (the default) has
	// a route that does not exist: the router's own 404, and no code path that
	// could open an outbound socket.
	LinkPreview LinkPreviewFunc

	// MediaSigner, MediaStore and MediaInfo together register GET /media/{key}
	// (CANT-311); with any nil the route does not exist. With Caller as well
	// they also register GET /device-media/{key} (CANT-463).
	MediaSigner *media.Signer
	MediaStore  media.Store
	MediaInfo   MediaInfoFunc

	// MediaURL derives a served URL from an opaque storage key. The same
	// deriver /sync and the hub use (CANT-84): two derivers here would be the
	// one way a REST-sent message's attachments could render a different URL
	// than the identical row served any other way.
	MediaURL func(storageKey string) string

	// MaxRESTBodyBytes bounds the two REST write routes' JSON body. Zero
	// means the default. SAME DERIVATION AS MaxFrameBytes, DELIBERATELY — a
	// review finding on CANT-75's PR: a fixed REST bound independent of the
	// configured message size let an operator raise CATENARY_MAX_MESSAGE_BYTES
	// and have the TRANSPORT refuse a message the store would have accepted,
	// which is the exact disagreement the two transports sharing one insert
	// exists to prevent. cmd/catenary computes this with the identical
	// expression it already used for the socket's MaxFrameBytes, so both
	// bounds move together.
	MaxRESTBodyBytes int64

	// Attach hands a session to the hub the moment it is bound and BEFORE
	// `ready` is written, and the returned detach runs when the session ends.
	// Optional: with none wired, sessions are served and nothing is fanned
	// out to them. The hub is a sub-task of CANT-22.
	Attach func(s *Session) (detach func())

	// Handle receives the client frames the door does not answer itself —
	// `read` and `typing`, which cross sockets, and `pong`, which answers the
	// hub's sibling probe (CANT-374). Optional, and the hub's; without it
	// those frames are dropped.
	Handle func(ctx context.Context, s *Session, f wire.ClientFrame)

	// MaxFrameBytes bounds one inbound socket frame. Zero means the default.
	MaxFrameBytes int64

	// HelloTimeout is how long an accepted socket has to say hello before the
	// door closes it with 4002 (statusHelloTimeout). Zero means
	// DefaultHelloTimeout — the same zero-means-default convention
	// MaxFrameBytes above already follows.
	//
	// PER-SERVER RATHER THAN PACKAGE-LEVEL, AND THAT IS THE WHOLE POINT
	// (CANT-115). This deadline used to be a package `var` that two tests
	// wrote to shorten or lengthen it, and the write raced an earlier test's
	// httptest server goroutine still reading it inside awaitHello. No
	// shipped code path ever wrote it, and none can now: serveSession is the
	// only reader and it resolves this field once per session, so two servers
	// in one binary hold two deadlines without sharing anything.
	//
	// NOT WIRED TO AN ENVIRONMENT VARIABLE, deliberately. Unlike the
	// heartbeat dial this is never announced on `ready` and no client derives
	// anything from it, so there is nothing for an operator to keep in sync;
	// cmd/catenary leaves it zero and takes the default.
	HelloTimeout time.Duration

	// HeartbeatIntervalSec and MissedPongLimit are CANT-23's deployed dial:
	// announced verbatim on `ready` as heartbeat_interval_sec /
	// missed_pong_limit, and what the session's own severance watchdog
	// derives its window from (socket.go's heartbeatWindow). Zero means
	// DefaultHeartbeatIntervalSec / DefaultMissedPongLimit — the same
	// zero-means-default convention MaxFrameBytes already follows.
	//
	// NEITHER IS BOUNDS-CHECKED HERE. cmd/catenary validates an operator's
	// override against the wire schema's own bounds before setup ever builds
	// a Deps, so a value that reaches this struct is already one `ready`'s
	// generated encoder-side peers (every client's decoder) would accept.
	HeartbeatIntervalSec int
	MissedPongLimit      int

	// Web is the web client, served from this listener (CANT-241). Nil means
	// no static route is registered at all — `GET /` stays the mux's own 404,
	// which is what a binary built without a client answers, and what the
	// provisioning listener answers always, because the bundle is never handed
	// to it.
	Web *webui.Bundle
}

// fullSHA is the only form /healthz reports as a sha. Readers compare it for
// equality, so an abbreviated or otherwise malformed stamp is null rather than
// a commit nothing will ever match.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// healthzBody is the estate's health contract. SHA is a pointer without
// omitempty: an unstamped build says null, and the field is never absent.
type healthzBody struct {
	Status  string  `json:"status"`
	Version string  `json:"version"`
	SHA     *string `json:"sha"`
}

// NewRouter builds the HTTP handler.
//
// The two probes answer different questions and must not be collapsed:
//
//	/healthz — is this process alive? No dependencies. If it answers, the
//	           binary is running, and a restart is the wrong remedy for a
//	           database that is merely down.
//	/readyz  — can this process serve traffic? Pings the database. A load
//	           balancer takes an unready instance out of rotation; it does
//	           not kill it.
//
// Collapsing them means a Postgres restart restarts every Catenary instance
// too, which turns a recoverable dependency outage into a reconnect storm
// across every open WebSocket.
func NewRouter(d Deps) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		body := healthzBody{Status: "ok", Version: d.Version}
		if fullSHA.MatchString(d.Commit) {
			body.SHA = &d.Commit
		}
		writeJSON(w, http.StatusOK, body)
	})

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if d.DB != nil {
			ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
			defer cancel()
			if err := d.DB.Ping(ctx); err != nil {
				d.Logger.Warn("readiness probe failed", "check", "database", "error", err)
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{
					"status": "unready",
					"check":  "database",
				})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	// Registered only when BOTH are supplied. See CallerID.
	if d.Sync != nil && d.CallerID != nil {
		mux.HandleFunc("GET /sync", syncHandler(d))
	}

	if d.Upload != nil && d.CallerID != nil && len(d.UploadCaps) > 0 {
		mux.HandleFunc("POST /uploads", uploadHandler(d))
	}

	if d.LinkPreview != nil && d.CallerID != nil {
		mux.HandleFunc("POST /link-previews", linkPreviewHandler(d))
	}

	if d.MediaSigner != nil && d.MediaStore != nil && d.MediaInfo != nil {
		mux.HandleFunc("GET /media/{key}", mediaHandler(d))
		if d.Caller != nil {
			mux.HandleFunc("GET /device-media/{key}", deviceMediaHandler(d))
		}
	}

	if d.Enroll != nil {
		mux.HandleFunc("POST /enroll", enrollHandler(d))
	}

	// CANT-97. Registered on its own seam rather than with Enroll: the two
	// routes mint credentials from different starting points and a deployment
	// that wired one without the other should get the safe absence rather than
	// a route backed by nothing.
	if d.Refresh != nil {
		mux.HandleFunc("POST /refresh", refreshHandler(d))
	}

	// CANT-117. Each on its own seam AND on CallerID, which is what scopes them
	// to one account: the safe absence is a route that does not exist rather
	// than one that cannot say whose devices it is serving.
	if d.Devices != nil && d.CallerID != nil {
		mux.HandleFunc("GET /devices", devicesHandler(d))
	}
	if d.RevokeOwnDevice != nil && d.CallerID != nil {
		mux.HandleFunc("POST /devices/{id}/revoke", revokeDeviceHandler(d))
	}
	if d.UpdateOwnDevice != nil && d.CallerID != nil {
		mux.HandleFunc("PATCH /devices/{id}", patchDeviceHandler(d))
	}
	if d.RevokeOtherDevices != nil && d.Caller != nil {
		mux.HandleFunc("POST /devices/revoke-others", revokeOtherDevicesHandler(d))
	}
	// CANT-428. Off unless an enrollment origin is configured.
	if d.canMintEnrollment() {
		mux.HandleFunc("POST /devices/enrollment", mintEnrollmentHandler(d, newEnrollLimiter(d.EnrollClock)))
	}

	// CANT-51. Both or neither, with Caller: a registration that cannot be
	// removed is not one to take.
	if d.SetPushToken != nil && d.ClearPushToken != nil && d.Caller != nil {
		mux.HandleFunc("PUT /push-token", setPushTokenHandler(d))
		mux.HandleFunc("DELETE /push-token", clearPushTokenHandler(d))
	}

	if d.SetMuted != nil && d.Caller != nil {
		mux.HandleFunc("PUT /conversations/{id}/mute", muteHandler(d))
	}

	// CANT-75. Both need a full Caller (device or bot), and the send route
	// additionally needs the fan-out read to build its response — see
	// Deps.Caller and Deps.MessageForFanout.
	if d.Send != nil && d.Caller != nil && d.MessageForFanout != nil {
		mux.HandleFunc("POST /conversations/{id}/messages", messagesHandler(d))
	}
	if d.FindOrCreateDirect != nil && d.Caller != nil {
		mux.HandleFunc("POST /conversations/direct", directConversationHandler(d))
	}
	if d.FindOrCreateSelf != nil && d.Caller != nil {
		mux.HandleFunc("POST /conversations/self", selfConversationHandler(d))
	}

	if d.CreateGroup != nil && d.Caller != nil {
		mux.HandleFunc("POST /conversations", createGroupHandler(d))
	}
	if d.Roster != nil && d.Caller != nil {
		mux.HandleFunc("GET /users", rosterHandler(d))
	}

	// All three or nothing. See Deps.Authenticate.
	if d.Authenticate != nil && d.Hello != nil && d.Send != nil {
		mux.HandleFunc("GET /ws", socketHandler(d))
	}

	if d.Web != nil {
		registerWebClient(mux, d.Web)
	}

	return requestLogger(d.Logger, mux)
}

// The static responses' fixed headers (CANT-231's routes-and-headers section).
const (
	// immutableCache is for /assets/*, which Vite content-hashes: a new build
	// is a new URL, so a cached copy can never be stale.
	immutableCache = "public, max-age=31536000, immutable"

	// revalidateCache is for the two unhashed files, `/` and `/favicon.svg`:
	// every load revalidates against the ETag, so a promote is visible on the
	// next reload with nothing to purge.
	revalidateCache = "no-cache"

	// documentCSP is the full policy, ruling 2's option B, landed one release
	// after the client first served (CANT-242) so that a page already known to
	// work is what it was checked against. Scripts come from this origin
	// only; styles allow inline (the Vue runtime sets style attributes) and
	// the Google Fonts stylesheet; nothing may frame the document.
	documentCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
)

// registerWebClient registers ONE EXACT, METHOD-SCOPED PATTERN PER FILE, and no
// subtree and no catch-all (ruling 1's pick: an unknown path is a 404). A
// literal `GET` pattern changes no answer the mux gives any other path — a
// catch-all was measured to turn `GET /enroll`, an unwired `GET /sync` and
// `POST /nope` into something else — and `GET` also serves `HEAD`.
//
// index.html is served at `/` ONLY; `/index.html` stays a 404. A bundle file
// whose path equals an API route panics here, at boot, as a duplicate pattern —
// which the image probe reports as a container that never answered.
func registerWebClient(mux *http.ServeMux, b *webui.Bundle) {
	for _, f := range b.Files() {
		pattern := "GET /" + f.Path
		if f.Path == webui.Index {
			pattern = "GET /{$}"
		}
		mux.Handle(pattern, staticHandler(f))
	}
}

// staticHandler serves one file from memory.
//
// NOT http.FileServer. It renders directory listings, redirects /index.html,
// and an embedded file's modification time is zero, so it would emit no
// validator and a `no-cache` document would be re-downloaded whole on every
// load. http.ServeContent with the ETag already set answers If-None-Match with
// a 304, and handles HEAD and ranges.
func staticHandler(f webui.File) http.Handler {
	assets := strings.HasPrefix(f.Path, "assets/")
	doc := f.Path == webui.Index
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", f.ContentType)
		h.Set("X-Content-Type-Options", "nosniff")
		if assets {
			h.Set("Cache-Control", immutableCache)
		} else {
			h.Set("Cache-Control", revalidateCache)
			h.Set("ETag", f.ETag)
		}
		if doc {
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Content-Security-Policy", documentCSP)
		}
		http.ServeContent(w, r, f.Path, time.Time{}, bytes.NewReader(f.Body))
	})
}

// syncHandler serves the reconnect and catch-up read.
//
// `after` is the client's cursor and defaults to 0, which is "I have nothing" —
// a fresh client and one that has lost its state are the same request. `limit`
// defaults and is bounded by the store, so a caller cannot ask for an unbounded
// read on a shared Postgres.
func syncHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		viewer, ok := d.CallerID(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}

		// A MALFORMED QUERY STRING IS NOT A wire ErrorCode, and this body is
		// deliberately not a ServerError. The enum has no member for "your
		// query string is unparseable" — the closest, `internal`, would be a
		// lie about whose fault it is, and adding one is a wire change under
		// CANT-74's unresolved compatibility policy. An HTTP 400 with a plain
		// body says the true thing without touching the contract.
		after, err := intParam(r, "after", 0)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "after must be a non-negative integer"})
			return
		}
		limit, err := intParam(r, "limit", 0)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "limit must be a non-negative integer"})
			return
		}

		page, err := d.Sync(r.Context(), viewer, after, int(limit))
		if err != nil {
			// The ids are what a reader needs to find the request again. No
			// message body reaches a log line, at any level.
			d.Logger.ErrorContext(r.Context(), "sync failed",
				"viewer_id", viewer, "after", after, "error", err)
			// THE CODE COMES FROM THE STORE, never from here. store.SendErrorFor
			// is the one door the CANT-83 guard leaves open, and it caught this
			// line writing "internal" as a literal — which is the second
			// decision about a code that the guard exists to forbid, arriving
			// in exactly the transport it was written for.
			//
			// THE BODY IS A wire.ServerError AND NOT THE store.SendError. Handing
			// the store type to the encoder emitted its Go field names —
			// `{"Code":"internal","Retryable":false,"RetryAfterSec":null,
			// "Cause":{}}` — which is PascalCase, carries no `type` tag, and
			// leaks the cause. ServerError is `additionalProperties: false`, so
			// every generated client would refuse to decode that: the one shape
			// the schema exists to guarantee, absent from the one response that
			// most needs a client to understand it. Translating here is what
			// makes SendError a store type rather than a wire type wearing the
			// wrong name.
			writeJSON(w, http.StatusInternalServerError, serverError(err, "sync failed"))
			return
		}
		writeJSON(w, http.StatusOK, page)
	}
}

// maxEnrollBody bounds what an unauthenticated caller may post.
//
// The body is two short strings. Without a bound, the one route that anybody
// on the internet can reach would read as much as it was sent before deciding
// it did not like it — and this endpoint has no rate limiter in front of it by
// decision, so the cheap protection is the one worth having.
const maxEnrollBody = 4 << 10

// enrollHandler serves POST /enroll: an install redeeming its enrollment token
// for a device id and its first credential pair.
//
// ONE REFUSAL SHAPE FOR EVERY CREDENTIAL FAILURE. Unknown token, expired,
// already redeemed, superseded, deactivated account — all of them are this
// same 401 with this same body. The alternative tells a prober which of its
// guesses was once a real token, and a distinct answer for a deactivated
// account confirms that the account exists. The store logs all five
// separately, which is the direction the information is allowed to travel:
// the plan declines a rate limiter here and names visibility as what stands in
// for it, and visibility has to be one-directional to be worth anything.
//
// A MALFORMED REQUEST IS A 400 AND NOT PART OF THAT RULE. Unparseable JSON, a
// token that is not shaped like a token, a missing device name — none of them
// says anything about whether a credential exists, and all of them are facts
// about the request the sender just wrote.
func enrollHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req wire.EnrollRequest
		// The GENERATED decoder, not a hand-rolled one: it enforces the
		// schema's constraints, so the token's encoding is checked here by the
		// same rule the TypeScript and Dart clients check it by.
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnrollBody)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "enroll request is not a valid EnrollRequest"})
			return
		}

		enrollment, err := d.Enroll(r.Context(), string(req.EnrollmentToken), req.DeviceName)
		switch {
		case errors.Is(err, store.ErrDeviceNameRequired):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "device_name must be 1 to 128 bytes"})
			return
		case errors.Is(err, store.ErrUnauthorized):
			// THE SAME BODY GET /sync WRITES, deliberately identical. There is
			// one way for this service to say "no" to a credential.
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		case err != nil:
			// No ids to log: there is no caller yet, and naming the token would
			// put a live credential in the service log.
			d.Logger.ErrorContext(r.Context(), "enrollment failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "enrollment failed"))
			return
		}

		writeJSON(w, http.StatusOK, wire.EnrollResponse{
			UserID:           wire.Uuid(enrollment.UserID.String()),
			DeviceID:         wire.Uuid(enrollment.DeviceID.String()),
			AccessToken:      wire.Token(enrollment.Access.Plaintext),
			AccessExpiresAt:  wire.Timestamp(enrollment.Access.ExpiresAt.UTC().Format(wireview.TimeLayout)),
			RefreshToken:     wire.Token(enrollment.Refresh.Plaintext),
			RefreshExpiresAt: wire.Timestamp(enrollment.Refresh.ExpiresAt.UTC().Format(wireview.TimeLayout)),
		})
	}
}

// maxRefreshBody bounds what an unauthenticated caller may post here.
//
// The body is one short string — shorter than /enroll's, which also carries a
// device name — and the reasoning is the same: this route takes a credential
// from anybody who can reach it and has no rate limiter in front of it, so it
// must not read what it was sent before deciding it did not like it.
const maxRefreshBody = 4 << 10

// refreshHandler serves POST /refresh: a device exchanging its refresh token
// for the next pair.
//
// THE DEVICE IS IDENTIFIED BY THE TOKEN RATHER THAN ALONGSIDE IT. RefreshRequest
// carries exactly one field, deliberately: a request that named its own device
// id would assert something the credential already proves, and the two could
// disagree. There is nothing to reconcile here because there is nothing to
// reconcile it against.
//
// ONE REFUSAL SHAPE, exactly as POST /enroll has, and for the same reason.
// Unknown token, already rotated, expired, revoked device, deactivated
// account — all of them are this same 401 with this same body, which is the
// same body GET /sync writes. The store logs all five apart, with the ids that
// resolve and never the token; the response distinguishes nothing, because a
// credential route with no limiter in front of it would otherwise be an oracle
// for which tokens once existed and which accounts do.
//
// A MALFORMED REQUEST IS A 400 AND NOT PART OF THAT RULE — it says nothing
// about whether a credential exists.
func refreshHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req wire.RefreshRequest
		// The GENERATED decoder, so the token's encoding is checked here by the
		// same rule the TypeScript and Dart clients check it by: a padded or
		// truncated credential is refused as malformed rather than looked up.
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRefreshBody)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "refresh request is not a valid RefreshRequest"})
			return
		}

		var proposed string
		if req.ProposedRefreshToken != nil {
			proposed = string(*req.ProposedRefreshToken)
		}
		rotated, err := d.Refresh(r.Context(), string(req.RefreshToken), proposed)
		switch {
		case errors.Is(err, store.ErrRefreshRetry):
			// 503, AND NEVER 401 (CANT-125). The rotation was neither performed
			// nor refused. A client treats Catenary's own 401 here as terminal
			// (CANT-123), so 401 would log a person out of a working device;
			// 500 would hide a condition the client recovers from by itself.
			//
			// `retry` SAYS WHICH OF THE TWO IT IS, because they ask for
			// opposite things. `fresh_proposal`: the token is still good —
			// send it again with a newly minted proposal, and Retry-After says
			// when. `present_proposal`: the rotation ALREADY COMMITTED — stop
			// presenting that token and present the proposal. That one carries
			// NO Retry-After, deliberately: repeating the request is the one
			// wrong move, and once ReuseGraceWindow passes the same bytes read
			// as a replay and revoke the device. A client that does not
			// recognise the value treats the 503 as an unknown outcome.
			body := map[string]string{"error": "refresh not performed", "retry": "present_proposal"}
			if errors.Is(err, store.ErrRefreshRetryFreshProposal) {
				body["retry"] = "fresh_proposal"
				w.Header().Set("Retry-After", "1")
			}
			writeJSON(w, http.StatusServiceUnavailable, body)
			return
		case errors.Is(err, store.ErrUnauthorized):
			// THE SAME BODY /enroll AND /sync WRITE, deliberately identical.
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		case err != nil:
			// Nothing to log but the failure: the store has already recorded
			// the refusal with the ids that resolved, and naming the token here
			// would put a live credential in the service log.
			d.Logger.ErrorContext(r.Context(), "refresh failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "refresh failed"))
			return
		}

		writeJSON(w, http.StatusOK, wire.RefreshResponse{
			AccessToken:      wire.Token(rotated.Access.Plaintext),
			AccessExpiresAt:  wire.Timestamp(rotated.Access.ExpiresAt.UTC().Format(wireview.TimeLayout)),
			RefreshToken:     wire.Token(rotated.Refresh.Plaintext),
			RefreshExpiresAt: wire.Timestamp(rotated.Refresh.ExpiresAt.UTC().Format(wireview.TimeLayout)),
		})
	}
}

// serverError is the 500 body: whatever the store refused with, as the frame
// the schema promises.
//
// errors.As rather than a type assertion, because the store wraps. The
// TRANSLATION ITSELF lives on store.SendError — the code is CANT-83's decision
// and building the frame here would mean naming a fallback code in this
// package, which is exactly the second decision the guard forbids. So this
// reads "who refused" and the store answers "what the client is told".
//
// A nil se is unreachable — SendErrorFor classifies every non-nil error — and
// Wire is nil-safe anyway rather than this relying on that.
func serverError(err error, message string) wire.ServerError {
	var se *store.SendError
	_ = errors.As(store.SendErrorFor(err), &se)
	return se.Wire(message)
}

// intParam reads a non-negative integer query parameter. Absent is the default;
// present-but-unparseable is an ERROR rather than the default, because a client
// sending ?after=abc has a bug and silently rewinding it to 0 would replay the
// entire log at them.
func intParam(r *http.Request, name string, def int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("api: %s %q is not a non-negative integer", name, raw)
	}
	return v, nil
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// statusRecorder captures the status code so the request log can report it.
// net/http gives the middleware no other way to see what the handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap and Hijack exist for the WebSocket upgrade in socket.go.
//
// Embedding http.ResponseWriter satisfies exactly that interface and nothing
// else, and EVERY request passes through this wrapper. coder/websocket's Accept
// begins with `w.(http.Hijacker)`, and http.NewResponseController needs Unwrap
// to follow — so without these the upgrade fails at runtime with "does not
// implement http.Hijacker", two files away from the middleware that caused it.
// CANT-17 wrote them ahead of CANT-22 for exactly that reason.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("api: %T does not implement http.Hijacker", s.ResponseWriter)
	}
	return h.Hijack()
}

// requestLogger emits one structured line per request.
//
// SUCCESSFUL probe requests are logged at debug rather than info. They are
// polled every few seconds forever, and at info they are most of the log by
// volume — which is how a real error gets scrolled past. They are still
// emitted, because a probe that started failing is worth being able to find.
//
// The order of the switch is load bearing: a probe that answers 4xx or 5xx is
// not routine traffic and keeps its level. Suppressing by path alone would
// hide the /readyz 503 that is the single most important line this service
// can emit.
func requestLogger(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		level := slog.LevelInfo
		switch {
		case rec.status >= 500:
			level = slog.LevelError
		case rec.status >= 400:
			level = slog.LevelWarn
		case r.URL.Path == "/healthz" || r.URL.Path == "/readyz":
			level = slog.LevelDebug
		}

		logger.LogAttrs(r.Context(), level, "http request",
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", rec.status),
			// Milliseconds as a float, not slog.Duration: that emits bare
			// nanoseconds under a key with no unit in it, which is a number
			// every reader has to be told how to interpret.
			slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
		)
	})
}
