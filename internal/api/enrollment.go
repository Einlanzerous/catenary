package api

// CANT-428 (CANT-366) — `POST /devices/enrollment`, "add a device": a signed-in
// person asks for a token that enrolls one more device on their own account.
//
// THIS OPENS A MINTING DOOR ON THE ROUTED LISTENER, so what it may not do is the
// point of the file:
//
//   - THE REQUEST NAMES NOBODY. No body, query or path value is read. The
//     account and the minting device are the access token's (Deps.Caller).
//   - EVERY REFUSAL ABOUT THE CALLER IS THE STORE'S. A bot, a deactivated
//     person and a revoked device are re-read under lock by
//     store.MintDeviceEnrollment; this file only maps the answer.
//   - THE LIMIT REFUSES BEFORE THE STORE IS CALLED, because a call that reaches
//     the store has already replaced the previous token.
//   - NEITHER THE TOKEN NOR THE LINK REACHES A LOG LINE OR AN ERROR BODY, and
//     the response is `Cache-Control: no-store`.

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
	"github.com/magos/catenary/internal/wireview"
)

// The mint limit (CANT-366): per account, a burst of three and then one every
// ten minutes. Constants rather than configuration, on the terms the token
// lifetimes are: the edge limiter covers only /enroll and /refresh, so this is
// the one bound there is on minting.
const (
	enrollMintBurst    = 3
	enrollMintInterval = 10 * time.Minute
)

// maxIdleEnrollBuckets is when allow starts dropping buckets that have
// refilled. A full bucket is the same as no bucket, so pruning never changes an
// answer.
const maxIdleEnrollBuckets = 1024

// enrollLimiter is a per-account token bucket, in process, on the shape of
// linkpreview.Limiter. It is kept as the one time at which each account's
// bucket is full again, so the arithmetic is whole durations and a refill at
// exactly ten minutes is exactly one token.
type enrollLimiter struct {
	mu   sync.Mutex
	now  func() time.Time
	full map[uuid.UUID]time.Time
}

func newEnrollLimiter(now func() time.Time) *enrollLimiter {
	if now == nil {
		now = time.Now
	}
	return &enrollLimiter{now: now, full: map[uuid.UUID]time.Time{}}
}

// allow takes one token for account. When there is none it takes nothing, and
// returns how long until there is one.
func (l *enrollLimiter) allow(account uuid.UUID) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	full, known := l.full[account]
	if full.Before(now) {
		full = now
	}
	if wait := full.Sub(now) - (enrollMintBurst-1)*enrollMintInterval; wait > 0 {
		return false, wait
	}
	if !known && len(l.full) >= maxIdleEnrollBuckets {
		for id, at := range l.full {
			if !at.After(now) {
				delete(l.full, id)
			}
		}
	}
	l.full[account] = full.Add(enrollMintInterval)
	return true, 0
}

// canMintEnrollment is the ONE predicate for "this server offers the route".
// NewRouter registers on it and GET /devices answers can_add_device from it, so
// the two cannot disagree.
func (d Deps) canMintEnrollment() bool {
	return d.MintDeviceEnrollment != nil && d.EnrollOrigin != "" && d.Caller != nil
}

func mintEnrollmentHandler(d Deps, limiter *enrollLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")

		caller, ok := d.Caller(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}

		// A bot takes nothing from the bucket, so it is answered 403 every time
		// rather than 429 from the fourth. The refusal itself is the store's.
		//
		// A mint that then fails is charged too, and not refunded: a commit
		// error does not say whether a token was written, and the limit is the
		// one bound there is on minting.
		if !caller.IsBot() {
			if allowed, wait := limiter.allow(caller.UserID); !allowed {
				secs := int64((wait + time.Second - 1) / time.Second)
				d.Logger.WarnContext(r.Context(), "enrollment mint refused", "reason", "rate limited",
					"user_id", caller.UserID, "device_id", caller.DeviceID, "retry_after_sec", secs)
				// Built from the store's table row, so the code, retryable and
				// status are not decided a second time here.
				var se *store.SendError
				_ = errors.As(store.SendErrorFor(store.ErrRateLimited), &se)
				limited := *se
				limited.RetryAfterSec = &secs
				w.Header().Set("Retry-After", strconv.FormatInt(secs, 10))
				writeJSON(w, limited.HTTPStatus(), limited.Wire("too many enrollment tokens; try again later"))
				return
			}
		}

		issued, err := d.MintDeviceEnrollment(r.Context(), caller)
		switch {
		case errors.Is(err, store.ErrBotCannotEnroll):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "a bot cannot add a device"})
			return
		case errors.Is(err, store.ErrUnauthorized):
			// Deactivated or revoked between authentication and the insert: the
			// same body every other refused credential gets.
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		case err != nil:
			d.Logger.ErrorContext(r.Context(), "enrollment mint failed",
				"user_id", caller.UserID, "device_id", caller.DeviceID, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "enrollment mint failed"))
			return
		}

		writeJSON(w, http.StatusOK, wire.DeviceEnrollmentResponse{
			EnrollmentToken:     wire.Token(issued.Plaintext),
			EnrollmentExpiresAt: wire.Timestamp(issued.ExpiresAt.UTC().Format(wireview.TimeLayout)),
			// The origin is configuration and never the request's Host: a
			// browser on one host would hand a phone an address it cannot use.
			// The token is in the fragment, which no HTTP request carries.
			Link: d.EnrollOrigin + "/#enroll=" + issued.Plaintext,
		})
	}
}
