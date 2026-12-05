package store

// CANT-28 — the four credential shapes, and the one function that answers
// "who is asking".
//
// THE MODEL IS FOUR SHAPES AND NOT TWO. The ticket names short-lived access
// and per-device rotating refresh; R6 settled the bootstrap ENROLLMENT token
// before this ticket existed, and a recorded ruling settled the BOT token. All
// four are minted here, in one encoding, and verified through one seam.
//
// WHERE THE EXCHANGE IS. The refresh-for-access rotation is a sub-task of
// CANT-29 filed review_mode: full (ruling 5), so that it gets the same
// line-by-line read as the reuse detection built over it. It landed in
// refresh.go beside this file: RotateRefresh owns the conditional write and the
// four doors it closes atomically, and insertRefresh there is the one INSERT
// both paths share. The columns it writes — family_id, replaced_by — are
// declared in 0007 with the rest.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrUnauthorized is every authentication failure, and there is deliberately
// only one of it.
//
// ONE REFUSAL SHAPE, GRANULAR ONLY IN THE LOG. `/enroll` is unauthenticated and
// has no rate limiter in front of it by decision, so a response that told an
// unknown token from an already-redeemed one would tell a prober which of its
// guesses was once real, and a distinct answer for a deactivated account would
// confirm that the account exists. The reasons are distinguished where they are
// useful and invisible where they are dangerous: every refusal below logs what
// it was and returns this.
var ErrUnauthorized = errors.New("store: unauthorized")

// ErrDeviceNameRequired is a redemption with nothing to call the device.
//
// A SEPARATE ERROR, AND NOT A SECOND AUTHENTICATION FAILURE. It is the
// caller's own malformed request rather than a credential that did not check
// out, so collapsing it into ErrUnauthorized would tell a client with a typo
// that its token was rejected. Nothing is leaked by saying so: the name is in
// the request the sender just wrote.
var ErrDeviceNameRequired = errors.New("store: device_name is required")

// The three lifetimes, as CANT-28 ruling 3 settled them.
//
// CONSTANTS RATHER THAN CONFIG, and the difference from Limits is the point:
// MaxMessageBytes is a deployment bound that internal/config can override, and
// these are a security posture the plan argued and a human picked. An
// environment variable here would be a way to quietly lengthen a lifetime
// without anybody re-reading the argument for it.
const (
	// AccessTokenLifetime is short because a leaked access token is useful
	// until it expires. It is NOT the revocation bound — ruling 0 makes
	// verification an indexed point-read, so a revoked credential stops
	// working on its next request whatever this says. Fifteen minutes buys
	// damage-limitation on a leak nobody noticed, which is the only thing it
	// is being asked to buy.
	AccessTokenLifetime = 15 * time.Minute

	// RefreshTokenLifetime is long enough that a phone in normal use never
	// re-authenticates, and short enough that a device forgotten in a drawer
	// falls out of the account within a quarter — which is the case device
	// revocation exists for and the one people forget to perform.
	RefreshTokenLifetime = 60 * 24 * time.Hour

	// EnrollmentTokenLifetime is the asymmetric one. Re-issue is free and R6
	// classes it as a rotation Provision may perform, so a too-short lifetime
	// costs one command and a too-long one leaves a standing key to an account
	// sitting in an old chat log. A week survives a weekend.
	EnrollmentTokenLifetime = 7 * 24 * time.Hour
)

// SpentCredentialRetention is how long a spent access or refresh token row
// survives, measured from its own issued_at, before CANT-118's sweep may
// remove it. See sweep.go for the sweep itself.
//
// A CONSTANT RATHER THAN CONFIG, on exactly the terms ReuseGraceWindow gets in
// refresh.go: this is a security posture a human picked, and an environment
// variable here would be a way to widen it without anybody re-reading the
// argument for it.
//
// ONE WINDOW FOR BOTH TABLES, STATED ONCE. access_tokens keeps the same
// window a refresh row does rather than a shorter one of its own, so there is
// one number this comment argues for rather than two, and one predicate that
// serves both — see sweepAccessTokensOnce and sweepRefreshTokensOnce.
//
// THE SEVEN-DAY MARGIN OVER RefreshTokenLifetime IS NOT CLOCK TOLERANCE. Clock
// skew at this scale is seconds, and ReuseGraceWindow already carries that
// argument where it belongs. It exists so "what became of that credential?"
// can still be answered for a week after the chain it belonged to died
// naturally — the same question enrollment_tokens' redeemed_at and
// superseded_at answer by never being deleted at all, sized down to a window
// here because, unlike those two columns, a spent credential really does have
// to go eventually or CANT-118's own `Done when` is not met.
//
// THE EXPOSURE THIS BUYS, STATED RATHER THAN LEFT TO BE FOUND — on
// ReuseGraceWindow's own terms, because a spent refresh row is NOT audit-only
// the way the ticket that opened this one first assumed. RotateRefreshProposing
// looks a presented token up by token_hash FIRST; once that row is swept,
// presenting the same plaintext again is "unknown credential" — a plain 401
// that never reaches refusalOutcome. So this window is also the HORIZON of
// CANT-29's reuse detection and CANT-125's routeCollision branch 3: past it, a
// stolen token replayed a second time invalidates nothing, because there is no
// row left for either detector to reason about.
//
// CONCRETELY: a thief rotates a stolen refresh token R first, into a
// successor only the thief holds. The victim's own device comes back and
// presents R more than this window after R was rotated — not merely after
// the theft — and is refused either way, but if R's row has been swept the
// thief's family is no longer revoked, because nothing records that R was
// ever spent. Inside the window this cannot happen: R's row, still present,
// is exactly what refusalOutcome reads to invalidate the family.
//
// ALSO TRUE, AND WORTH NAMING RATHER THAN DISCOVERING: once R's row is swept,
// hash(R) is no longer UNIQUE-constrained against, so it becomes proposable
// again under routeCollision branch 1 — a caller who now proposes R as their
// OWN successor does not collide at all, and gets back a live refresh_tokens
// row whose token_hash is hash(R), in THEIR OWN family. That row is what
// RotateRefreshProposing's lookup (`WHERE r.token_hash = $1`) then resolves to
// for anyone who presents R afterwards — including R's original holder, or an
// attacker who captured it before it was swept — so a very late presentation
// of R rotates the PROPOSER's family rather than answering "unknown
// credential". It still requires already knowing R's plaintext, so it hands
// nobody a credential they did not already hold; the honest description is "a
// swept hash can be re-bound to a different family", not "harmless".
const SpentCredentialRetention = RefreshTokenLifetime + 7*24*time.Hour

// TokenBytes is the entropy behind every credential this service issues.
//
// ONE LENGTH FOR ALL FOUR SHAPES. A shape-specific length would leak which
// kind of credential a string is to anyone who saw one, and it would give the
// enrollment token — the only one a person ever handles — its own quiet
// pressure to be shortened.
const TokenBytes = 32

// MintToken returns a new credential and the hash to store for it.
//
// THE PLAINTEXT IS RETURNED EXACTLY ONCE AND NEVER STORED. Everything below
// writes the hash; the string itself exists in the response that carries it
// and nowhere else, which is what makes a database copy something other than a
// key ring.
//
// base64url WITHOUT padding, because CANT-28 ruling 1 puts the access token on
// Sec-WebSocket-Protocol — the only request header a browser can set on a
// WebSocket — and that header carries RFC 6455 subprotocol names, each an RFC
// 7230 `token`. `/` and `=` are NOT legal in one; `+` is, which is exactly why
// the rule is stated as an alphabet rather than as a list of characters to
// avoid. Standard base64 produces `+`, `/` and, padded, `=`; base64url's `-`
// and `_` sidestep the question entirely. An intermediary is entitled to
// mangle an illegal value rather than refuse it, which is a bug debugged from
// a browser console at the far end of CANT-22.
//
// The wire schema's `Token` pattern is that alphabet, so all three generated
// decoders enforce the same rule and neither client can get it wrong quietly.
func MintToken() (plaintext string, hash []byte, err error) {
	raw := make([]byte, TokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("store: mint token: %w", err)
	}
	plaintext = base64.RawURLEncoding.EncodeToString(raw)
	return plaintext, HashToken(plaintext), nil
}

// HashToken is how a presented credential becomes a lookup key.
//
// SHA-256 AND NOT A PASSWORD KDF, DELIBERATELY. Argon2 or bcrypt is the right
// answer for something a person chose and the wrong one for these. A token is
// 32 bytes from a CSPRNG, so there is no dictionary and no candidate set for a
// slow hash to slow an attacker down over — and ruling 0 makes verification an
// indexed point-read on every authenticated request, which a per-row salt
// makes impossible. The entropy is the defence. The hash is only here so that
// a leaked database is not a set of working credentials.
func HashToken(plaintext string) []byte {
	sum := sha256.Sum256([]byte(plaintext))
	return sum[:]
}

// tokensEqual compares two hashes without a timing signal.
//
// Belt and braces over an indexed equality lookup, which already leaks nothing
// useful: it is here so that a later caller comparing hashes in Go does not
// have to notice the question.
func tokensEqual(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }

// Caller is who a credential resolves to.
//
// DeviceID is uuid.Nil for a bot, which has none and must not pretend to. That
// is not a missing value: it is the distinction between a credential that can
// be revoked as a phone and one that can only be revoked as itself.
type Caller struct {
	UserID   uuid.UUID
	DeviceID uuid.UUID
	Kind     string
}

// IsBot reports whether this caller is a service account.
func (c Caller) IsBot() bool { return c.Kind == "bot" }

// IssuedToken is a credential as its holder receives it: once, in plaintext,
// with the moment it stops working.
//
// ExpiresAt is served rather than left for a client to compute from a lifetime
// it hard-codes, which is how the two drift apart the first time a lifetime
// changes. A bot token's is the zero time, meaning it does not expire.
type IssuedToken struct {
	Plaintext string
	ExpiresAt time.Time
}

// Enrollment is everything a new install learns at redemption.
type Enrollment struct {
	UserID   uuid.UUID
	DeviceID uuid.UUID
	Access   IssuedToken
	Refresh  IssuedToken
}

// MaxDeviceNameBytes bounds what a device may call itself.
//
// Bounded HERE rather than in the wire schema, and the reason is worth
// recording: the generators enforce `pattern`, `minimum` and `maximum` and
// would silently ignore a `minLength`. A schema constraint that no decoder
// checks is worse than no constraint, because in review it reads as protection.
const MaxDeviceNameBytes = 128

// Authenticate resolves a presented credential to its caller, and is the ONLY
// place this service decides that a request is allowed to proceed.
//
// ONE SEAM, FOUR REFUSALS. A rule enforced in three handlers is a rule that is
// enforced in two of them a quarter from now — the same argument CANT-83 makes
// for having one error-code table. CallerID on the router is a thin adapter
// over this, and CANT-22's upgrade calls the same function.
//
// THE DEACTIVATED-USER CHECK IS NOT AN EXTRA. R6 chose disable-then-revoke for
// Purser's offboard over the reverse ordering, and the whole argument rests on
// one sentence: "a disabled account cannot refresh a token or enroll a device".
// That is a claim about this function. If only devices.revoked_at were checked,
// R6's deliberately-accepted half-done state — a disabled account with some
// devices still un-revoked — would keep authenticating, and the offboard would
// fail open in exactly the way the rejected ordering was rejected for.
//
// Before this ticket, no query in this service read users.deactivated_at.
func (s *Store) Authenticate(ctx context.Context, presented string) (Caller, error) {
	if presented == "" {
		// DEBUG, NOT WARN, AND THIS IS THE ONE CASE THAT GETS THE QUIETER
		// LEVEL. Every other refusal below is somebody presenting something;
		// this is somebody presenting nothing, which the request log already
		// records as a 401 on an authenticated route. At WARN it would be a
		// second line per anonymous probe on a service with no rate limiter,
		// which is a log-volume lever anyone on the internet could pull.
		s.logger.DebugContext(ctx, "authentication refused", "reason", "no credential presented")
		return Caller{}, ErrUnauthorized
	}

	// Hashed once. The lookup and the comparison below must be the same bytes,
	// and computing it twice is how they would stop being.
	presentedHash := HashToken(presented)

	var (
		tokenID       uuid.UUID
		c             Caller
		deviceID      *uuid.UUID
		expiresAt     *time.Time
		tokenRevoked  *time.Time
		deviceRevoked *time.Time
		deactivated   *time.Time
		storedHash    []byte
	)
	// ONE QUERY, THREE TABLES. The join is what makes revocation immediate:
	// devices.revoked_at and users.deactivated_at are read on the same request
	// that reads the token, so there is no cached answer to go stale between a
	// revocation and the next call.
	err := s.pool.QueryRow(ctx, `
		SELECT a.id, a.token_hash, a.user_id, a.device_id, a.expires_at, a.revoked_at,
		       d.revoked_at, u.deactivated_at, u.kind
		  FROM access_tokens a
		  JOIN users u ON u.id = a.user_id
		  LEFT JOIN devices d ON d.id = a.device_id
		 WHERE a.token_hash = $1`,
		presentedHash).
		Scan(&tokenID, &storedHash, &c.UserID, &deviceID, &expiresAt, &tokenRevoked,
			&deviceRevoked, &deactivated, &c.Kind)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// The token id is unknown here by definition, so there is nothing to
		// name but the fact. The credential itself is never logged.
		s.logger.WarnContext(ctx, "authentication refused", "reason", "unknown credential")
		return Caller{}, ErrUnauthorized
	case err != nil:
		return Caller{}, fmt.Errorf("store: authenticate: %w", err)
	}

	// The lookup was an equality match on an indexed column, so this can only
	// fail if the index and the row disagree. Checked anyway, in constant time,
	// so that the comparison exists in the one place a reader looks for it.
	if !tokensEqual(storedHash, presentedHash) {
		s.logger.WarnContext(ctx, "authentication refused", "reason", "hash mismatch", "token_id", tokenID)
		return Caller{}, ErrUnauthorized
	}

	now := ServerTime()
	switch {
	case tokenRevoked != nil:
		s.logger.WarnContext(ctx, "authentication refused", "reason", "token revoked", "token_id", tokenID)
		return Caller{}, ErrUnauthorized
	// NULL expires_at means "never", and 0007's CHECK ties it to a NULL
	// device_id so only a bot's token can hold one. A person's fifteen minutes
	// is never one bad INSERT away from forever.
	case expiresAt != nil && !expiresAt.After(now):
		// INFO, NOT WARN, AND IT IS THE ONLY REFUSAL HERE THAT MOVED (CANT-129).
		// The three below it — token revoked, device revoked, account deactivated
		// — are a credential being ADMINISTERED, and a person should see them.
		// An expired access token is the design working: CANT-31's record §1
		// makes the reactive refresh "not optional", and a browser has no other
		// way to learn its token is stale, because a failed upgrade's HTTP status
		// is invisible to it. So a client meeting this line is doing what it was
		// told to. WARN on this path now means something happened.
		//
		// THE OTHER EXPIRED-CREDENTIAL REFUSALS STAY WARN, and they are not this
		// one: `refresh refused` / `token expired` in refresh.go is an expired
		// REFRESH token, and `enrollment refused` / `expired` in RedeemEnrollment
		// below is an expired enrollment token. Both are credentials that have
		// ENDED — the device cannot recover on its own and a person has to
		// re-invite it — where this one is cured by the next /refresh. So
		// `token expired` is logged at two levels in this package and nowhere
		// else; TestAnExpiredAccessTokenIsRefusedAtInfoAndTheAdministeredRefusalsStayWarn
		// pins all three. The token_id stays, so the quieter level costs no detail.
		s.logger.InfoContext(ctx, "authentication refused", "reason", "token expired", "token_id", tokenID)
		return Caller{}, ErrUnauthorized
	case deviceRevoked != nil:
		s.logger.WarnContext(ctx, "authentication refused", "reason", "device revoked", "token_id", tokenID, "device_id", deviceID)
		return Caller{}, ErrUnauthorized
	case deactivated != nil:
		s.logger.WarnContext(ctx, "authentication refused", "reason", "account deactivated", "token_id", tokenID, "user_id", c.UserID)
		return Caller{}, ErrUnauthorized
	}

	if deviceID != nil {
		c.DeviceID = *deviceID
		s.touchDevice(ctx, *deviceID, now)
	}
	return c, nil
}

// LastSeenInterval is the most often one device's last_seen_at is written —
// CANT-365 ruling 3.
const LastSeenInterval = 5 * time.Minute

// lastSeenWrites is the in-process half of the last_seen_at throttle: the last
// time this process attempted a write for each device.
//
// A PACKAGE VARIABLE, AND THE REASON IS THE SCOPE OF THE EDIT. The ruling puts
// this write in tokens.go and nowhere else, and a per-Store field would mean
// editing store.go's struct. The key is a device id, unique across stores and
// databases, so two Stores in one process (only tests build that) cannot
// collide.
//
// BOUNDED, per the ruling: once it holds more than lastSeenPruneAbove entries,
// entries older than the interval are dropped on the next insert.
var lastSeenWrites = struct {
	sync.Mutex
	at map[uuid.UUID]time.Time
	wg sync.WaitGroup // in-flight writes, for tests to wait on
}{at: map[uuid.UUID]time.Time{}}

const (
	lastSeenPruneAbove   = 1024
	lastSeenWriteTimeout = 3 * time.Second
	// lastSeenRetryAfter is how soon a device whose write the SQL condition
	// refused (the stored value is still inside the interval, as after a
	// restart) tries again, so the stored value cannot trail the real last
	// request by close to two intervals.
	lastSeenRetryAfter = time.Minute
)

// touchDevice records that a device just authenticated, at most once per
// LastSeenInterval, and never makes the request wait for it.
//
// THE THROTTLE ONLY SAVES ROUND TRIPS; IT DECIDES NOTHING ABOUT ACCESS. It runs
// after every refusal above has passed, so a revoked device never reaches it,
// and its UPDATE also names `revoked_at IS NULL` and the interval itself, so a
// stale map entry, a restart or a second replica cannot advance a revoked
// device's value or write it more often than the interval.
//
// THE WRITE RUNS ON A GOROUTINE WITH A CONTEXT DETACHED FROM THE REQUEST AND A
// SHORT TIMEOUT. The response never waits on it (not even behind a lock an
// offboard holds on the row), and a client that hangs up mid-write cannot turn
// a healthy write into a warning.
//
// A FAILED WRITE IS LOGGED AND NEVER FAILS THE REQUEST. A last-seen display is
// not worth a 500, and the entry is dropped so the next request tries again.
func (s *Store) touchDevice(ctx context.Context, deviceID uuid.UUID, now time.Time) {
	lastSeenWrites.Lock()
	if prev, ok := lastSeenWrites.at[deviceID]; ok && now.Sub(prev) < LastSeenInterval {
		lastSeenWrites.Unlock()
		return
	}
	if len(lastSeenWrites.at) > lastSeenPruneAbove {
		for id, at := range lastSeenWrites.at {
			if now.Sub(at) >= LastSeenInterval {
				delete(lastSeenWrites.at, id)
			}
		}
	}
	lastSeenWrites.at[deviceID] = now
	lastSeenWrites.wg.Add(1)
	lastSeenWrites.Unlock()

	wctx := context.WithoutCancel(ctx)
	go func() {
		defer lastSeenWrites.wg.Done()
		wctx, cancel := context.WithTimeout(wctx, lastSeenWriteTimeout)
		defer cancel()

		tag, err := s.pool.Exec(wctx, `
			UPDATE devices SET last_seen_at = now()
			 WHERE id = $1 AND revoked_at IS NULL
			   AND (last_seen_at IS NULL OR last_seen_at < now() - make_interval(secs => $2))`,
			deviceID, LastSeenInterval.Seconds())
		switch {
		case err != nil:
			lastSeenWrites.Lock()
			delete(lastSeenWrites.at, deviceID)
			lastSeenWrites.Unlock()
			s.logger.WarnContext(wctx, "device last seen write failed", "device_id", deviceID, "error", err)
		case tag.RowsAffected() == 0:
			// The stored value is still inside the interval. Rewind the entry
			// so the retry comes in lastSeenRetryAfter and not a full interval.
			lastSeenWrites.Lock()
			lastSeenWrites.at[deviceID] = now.Add(-(LastSeenInterval - lastSeenRetryAfter))
			lastSeenWrites.Unlock()
		}
	}()
}

// IssueEnrollmentToken mints the bootstrap credential for one person, opening
// its own transaction, and is what `soakrig provision`
// (server/cmd/soakrig/provision.go) calls.
//
// A THIN WRAPPER, SINCE CANT-130. issueEnrollmentTokenTx below is the actual
// work; this just gives it a transaction and commits it, on publishRevocation
// and RevokeDevice's own shape in this file — a tx-taking function underneath
// a pool-taking one that opens a transaction around it and nothing else. It
// stays, unchanged, so soakrig keeps compiling against it.
//
// R6'S RE-INVITE CASE, WHICH LYCEUM'S CONNECTOR GETS WRONG. Provision must be
// able to re-issue, and re-issuing must leave exactly ONE redeemable token. The
// supersede below is half of that; the other half is the partial unique index
// in 0007, which turns forgetting it into a constraint violation rather than
// into a second live invitation nobody notices until two devices enroll.
func (s *Store) IssueEnrollmentToken(ctx context.Context, userID uuid.UUID) (IssuedToken, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return IssuedToken{}, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	issued, err := issueEnrollmentTokenTx(ctx, tx, userID)
	if err != nil {
		return IssuedToken{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return IssuedToken{}, fmt.Errorf("store: commit: %w", err)
	}
	return issued, nil
}

// issueEnrollmentTokenTx is IssueEnrollmentToken's work, ON THE CALLER'S OWN
// TRANSACTION — CANT-130's EnsurePerson is the first caller that needs it
// atomic with something else: minting a token for a person it just inserted,
// or for one it is about to hand back as already existing, in the SAME
// transaction that decided which, so a crash between the two can never leave
// an account with no way to redeem. Unexported: nothing outside this package
// has a transaction to hand it.
func issueEnrollmentTokenTx(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (IssuedToken, error) {
	plaintext, hash, err := MintToken()
	if err != nil {
		return IssuedToken{}, err
	}
	expires := ServerTime().Add(EnrollmentTokenLifetime)

	// Superseded rather than deleted, on the same argument redeemed_at gets:
	// "what became of that invitation?" is a question somebody asks precisely
	// when something has gone wrong, and a deleted row cannot answer it.
	if _, err := tx.Exec(ctx, `
		UPDATE enrollment_tokens SET superseded_at = now()
		 WHERE user_id = $1 AND redeemed_at IS NULL AND superseded_at IS NULL`, userID); err != nil {
		return IssuedToken{}, fmt.Errorf("store: supersede enrollment token: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO enrollment_tokens (id, user_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4)`, uuid.New(), userID, hash, expires); err != nil {
		return IssuedToken{}, fmt.Errorf("store: issue enrollment token: %w", err)
	}

	return IssuedToken{Plaintext: plaintext, ExpiresAt: expires}, nil
}

// RedeemEnrollment turns a bootstrap token into a device and its first pair.
//
// THE LOCKS THIS TAKES, in the form internal/store/messages.go asks for —
// "anything that later locks a user or member row owes the same argument":
//
//   - enrollment_tokens, FOR UPDATE, on the one row being redeemed. Nothing else
//     in this service touches that table, so it orders against nothing.
//   - users is NOT LOCKED. deactivated_at is read with no lock at all; the
//     devices insert then takes KEY SHARE on users(id) through its foreign key,
//     which is exactly the lock messages.go already argues is safe against a
//     FOR NO KEY UPDATE deactivation. A SELECT … FOR UPDATE here would be
//     strictly stronger than that argument allows.
//   - the refresh and access inserts take KEY SHARE on the devices row this
//     transaction just created, so nothing can contend for it.
//   - log_counter is never drawn. No message is inserted, so this never enters
//     the deployment-wide serialised section and orders against nothing in it.
//
// THE RACE THAT LEAVES OPEN IS CLOSED AT AUTHENTICATION, NOT HERE, AND THAT IS
// R6'S OWN ARGUMENT. A deactivation committing between the unlocked read and
// the insert lets a device row be created for an account that is now disabled,
// because KEY SHARE and FOR NO KEY UPDATE do not conflict and both commit. That
// device is then refused on every request by Authenticate. What is left behind
// is a stray row and no access — R6's explicitly-accepted half-done state,
// arriving from the other direction.
//
// SINCE CANT-134 THAT ACCEPTANCE HAS A SECOND HALF, AND IT IS NOT THIS
// FUNCTION'S. "Refused while the account is disabled" was a complete answer
// only while nothing could ever re-enable one; ruling 5 made EnsurePerson
// reactivate, and clearing `deactivated_at` over a stray device would hand it
// back its refresh and access tokens, live. So THE REVERSAL REVOKES FOR ITSELF:
// offboard.go's reactivateTx runs the offboard's whole sweep, in the
// transaction that clears the column, before it clears it. Nothing changes
// here — the race is still accepted and still closed at authentication — but
// the sentence above is no longer the end of it.
func (s *Store) RedeemEnrollment(ctx context.Context, presented, deviceName string) (Enrollment, error) {
	// Before the pool is touched, on the SendMessage pattern: a malformed
	// request should not cost a connection.
	if deviceName == "" || utf8.RuneCountInString(deviceName) == 0 {
		return Enrollment{}, ErrDeviceNameRequired
	}
	if len(deviceName) > MaxDeviceNameBytes {
		return Enrollment{}, fmt.Errorf("store: device_name is %d bytes, limit is %d: %w",
			len(deviceName), MaxDeviceNameBytes, ErrDeviceNameRequired)
	}
	if presented == "" {
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "empty credential")
		return Enrollment{}, ErrUnauthorized
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Enrollment{}, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		tokenID      uuid.UUID
		userID       uuid.UUID
		expiresAt    time.Time
		redeemedAt   *time.Time
		supersededAt *time.Time
	)
	// FOR UPDATE is what makes single-use hold against two simultaneous
	// redemptions rather than only against a later one. Both find the row; one
	// waits; the loser then reads redeemed_at set and is refused.
	err = tx.QueryRow(ctx, `
		SELECT id, user_id, expires_at, redeemed_at, superseded_at
		  FROM enrollment_tokens WHERE token_hash = $1 FOR UPDATE`,
		HashToken(presented)).Scan(&tokenID, &userID, &expiresAt, &redeemedAt, &supersededAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "unknown token")
		return Enrollment{}, ErrUnauthorized
	case err != nil:
		return Enrollment{}, fmt.Errorf("store: redeem: %w", err)
	}

	now := ServerTime()
	switch {
	case redeemedAt != nil:
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "already redeemed", "token_id", tokenID)
		return Enrollment{}, ErrUnauthorized
	case supersededAt != nil:
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "superseded", "token_id", tokenID)
		return Enrollment{}, ErrUnauthorized
	case !expiresAt.After(now):
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "expired", "token_id", tokenID)
		return Enrollment{}, ErrUnauthorized
	}

	// Read, not locked. See the lock note above.
	var deactivated *time.Time
	var kind string
	if err := tx.QueryRow(ctx,
		`SELECT deactivated_at, kind FROM users WHERE id = $1`, userID).
		Scan(&deactivated, &kind); err != nil {
		return Enrollment{}, fmt.Errorf("store: redeem: load user: %w", err)
	}
	switch {
	case deactivated != nil:
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "account deactivated",
			"token_id", tokenID, "user_id", userID)
		return Enrollment{}, ErrUnauthorized
	case kind != "person":
		// A bot has no device and must not acquire one. Purser never issues a
		// bot an enrollment token, so reaching this means something else did.
		s.logger.WarnContext(ctx, "enrollment refused", "reason", "not a person",
			"token_id", tokenID, "user_id", userID)
		return Enrollment{}, ErrUnauthorized
	}

	deviceID := uuid.New()
	if _, err := tx.Exec(ctx,
		`INSERT INTO devices (id, user_id, name) VALUES ($1, $2, $3)`,
		deviceID, userID, deviceName); err != nil {
		return Enrollment{}, fmt.Errorf("store: redeem: insert device: %w", err)
	}

	refresh, err := issueRefresh(ctx, tx, deviceID, now)
	if err != nil {
		return Enrollment{}, err
	}
	access, err := issueAccess(ctx, tx, userID, &deviceID, now)
	if err != nil {
		return Enrollment{}, err
	}

	// redeemed_by_device is set here and not left NULL: 0007 CHECKs that it
	// travels with redeemed_at, so a redemption always says what redeemed it.
	if _, err := tx.Exec(ctx, `
		UPDATE enrollment_tokens SET redeemed_at = now(), redeemed_by_device = $2
		 WHERE id = $1`, tokenID, deviceID); err != nil {
		return Enrollment{}, fmt.Errorf("store: redeem: mark redeemed: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Enrollment{}, fmt.Errorf("store: commit: %w", err)
	}
	s.logger.InfoContext(ctx, "device enrolled",
		"token_id", tokenID, "user_id", userID, "device_id", deviceID)
	return Enrollment{UserID: userID, DeviceID: deviceID, Access: access, Refresh: refresh}, nil
}

// issueRefresh writes the first token of a family.
//
// THE FIRST TOKEN'S family_id IS ITS OWN id, and every rotation carries it
// forward. That is what makes "invalidate the family" one predicate over one
// column rather than a walk back up a chain of replaced_by — which matters
// because CANT-29 runs it at the moment it has just decided something is
// wrong, and a walk is a loop that can be interrupted half-done.
func issueRefresh(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, now time.Time) (IssuedToken, error) {
	// ITS OWN FAMILY, LITERALLY: one id, passed as both the row's id and its
	// family_id. CANT-97's rotation carries that value forward rather than
	// minting a new one, and the INSERT itself lives in refresh.go so the two
	// paths cannot come to disagree about a column.
	id := uuid.New()
	return insertRefresh(ctx, tx, id, deviceID, id, now)
}

// issueAccess writes one access token. device is nil for a bot, and 0007's
// CHECK then requires the expiry to be NULL too.
func issueAccess(ctx context.Context, tx pgx.Tx, userID uuid.UUID, device *uuid.UUID, now time.Time) (IssuedToken, error) {
	plaintext, hash, err := MintToken()
	if err != nil {
		return IssuedToken{}, err
	}
	var expires *time.Time
	var issued IssuedToken
	if device != nil {
		e := now.Add(AccessTokenLifetime)
		expires, issued.ExpiresAt = &e, e
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO access_tokens (id, token_hash, user_id, device_id, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, uuid.New(), hash, userID, device, expires); err != nil {
		return IssuedToken{}, fmt.Errorf("store: issue access token: %w", err)
	}
	issued.Plaintext = plaintext
	return issued, nil
}

// IssueBotToken mints the long-lived non-rotating credential for a service
// account. CANT-73 owns the surface that calls it — the admin page behind
// Access, or a CLI subcommand — and never Purser, which provisions people.
//
// The plaintext is returned exactly once and cannot be recovered afterwards.
func (s *Store) IssueBotToken(ctx context.Context, userID uuid.UUID) (IssuedToken, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return IssuedToken{}, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var kind string
	if err := tx.QueryRow(ctx, `SELECT kind FROM users WHERE id = $1`, userID).Scan(&kind); err != nil {
		return IssuedToken{}, fmt.Errorf("store: issue bot token: load user: %w", err)
	}
	// The half of the shape a CHECK constraint cannot see. 0007 requires a
	// device-less token to have no expiry; it cannot also require that such a
	// row's user is a bot, because a CHECK reads one table. This is that half,
	// and it is why a person can never be handed a credential that never expires.
	if kind != "bot" {
		return IssuedToken{}, fmt.Errorf("store: issue bot token: user %s is a %s, not a bot", userID, kind)
	}

	issued, err := issueAccess(ctx, tx, userID, nil, ServerTime())
	if err != nil {
		return IssuedToken{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return IssuedToken{}, fmt.Errorf("store: commit: %w", err)
	}
	s.logger.InfoContext(ctx, "bot token issued", "user_id", userID)
	return issued, nil
}

// RevokeDevice ends a device's access, everywhere, at once.
//
// THE WRITE LANDS HERE RATHER THAN IN CANT-30, and the reason is the property
// rather than the size. A revocation and its notification must be atomic — the
// same argument CANT-18's ruling 2 makes for pg_notify inside SendMessage's
// transaction: Postgres delivers a NOTIFY at commit, so a notification cannot
// exist without its cause or the reverse. A helper handed to another ticket
// could be called outside a transaction, or before the UPDATE, or after a
// branch that returns early, and nothing would say so. CANT-30 builds the list
// and the surface over this; it does not have to get this right again.
//
// IDEMPOTENT, BY THE revoked_at IS NULL GUARD, and that is R6's requirement
// rather than tidiness. Deprovision fans out over a person's devices and may
// half-succeed, so the retry that mops up the stragglers must not re-notify
// every device it already revoked. A second call returns false and publishes
// nothing.
//
// THE LOCK IS FOR NO KEY UPDATE, which is what a non-key UPDATE takes, and
// internal/store/messages.go:66 has already argued it: it does not conflict
// with the KEY SHARE the send path takes on the same row through
// messages.sender_device_id, so a revocation cannot block a send or deadlock
// against one. That note anticipated this write; it is not a new obligation.
//
// SEVERING THE LIVE SOCKET IS NOT HERE. It is CANT-30's, by its own `Done
// when`, over the channel this publishes on — and CANT-30 also owns the gap
// case, because Postgres queues nothing for a disconnected listener and a
// revocation has no cursor to resync from. The answer there is to re-check the
// instance's own live sessions on OnGap; it is cheap, and it is named so that
// it is not discovered.
func (s *Store) RevokeDevice(ctx context.Context, deviceID uuid.UUID) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userID uuid.UUID
	err = tx.QueryRow(ctx, `
		UPDATE devices SET revoked_at = now()
		 WHERE id = $1 AND revoked_at IS NULL
		 RETURNING user_id`, deviceID).Scan(&userID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Unknown device, or already revoked. Both are "nothing changed", and
		// the caller is told which by the false rather than by an error: a
		// retry finding its work already done is success.
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: revoke device: %w", err)
	}

	if err := publishRevocation(ctx, tx, deviceID); err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit: %w", err)
	}
	s.logger.InfoContext(ctx, "device revoked", "device_id", deviceID, "user_id", userID)
	return true, nil
}

// publishRevocation is the notify half of a device revocation, shared by the
// two revocations in this file and by RevokeOtherDevices (devices_others.go,
// CANT-395), once per device it revokes.
//
// IT TAKES THE TRANSACTION RATHER THAN THE POOL, and that is the whole point of
// it being a function. The property CANT-18's ruling 2 asks for is that the
// notification cannot exist without its cause or the reverse, and a helper that
// took a pool could be called outside the transaction — or after the commit —
// with nothing in the signature to say so. Taking `tx` makes the property the
// only thing a caller can express.
//
// refresh.go's invalidateFamily is a third publisher and still has its own
// copy; it is a fourth write in a longer transaction and predates this helper,
// so it is named here rather than quietly left out.
func publishRevocation(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) error {
	if err := publishRevocationPayload(ctx, tx, RevocationPayload{DeviceID: &deviceID}); err != nil {
		return fmt.Errorf("store: revoke device: %w", err)
	}
	return nil
}

// publishRevocationPayload is the notify itself, shared since CANT-134 with the
// USER-subject publisher (offboard.go's publishUserRevocation).
//
// ONE IMPLEMENTATION RATHER THAN TWO NEAR-IDENTICAL SIX-LINERS, because what
// these functions exist to guarantee is a single property — the notify happens
// on the caller's transaction, so it cannot exist without its cause or the
// reverse — and a property with two implementations is a property that holds in
// one of them a quarter from now. The two named wrappers stay, so a call site
// still says which subject it is publishing.
//
// Loud rather than silent on an encode failure: a revocation that committed
// without its notification would leave a severed device holding a live socket,
// and the person who asked for it would have no way to know.
func publishRevocationPayload(ctx context.Context, tx pgx.Tx, p RevocationPayload) error {
	payload, err := p.Encode()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, RevocationChannel, payload); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return nil
}

// DeviceRow is one device as its owner sees it — CANT-117.
//
// NO CREDENTIAL AND NO user_id. A device list is served to the person who owns
// it, who already knows whose it is, and the tokens hanging off a device are
// never served, listed or counted. RevokedAt is nil for a live device, which is
// the encoding the wire uses too: absent means live.
//
// Kind, Client and LastSeenAt are nil until something has written them: Kind
// and Client by the install's own PATCH (CANT-394), LastSeenAt by Authenticate.
// Nil is "never", which an older client that reports nothing leaves in place.
type DeviceRow struct {
	ID         uuid.UUID
	Name       string
	CreatedAt  time.Time
	RevokedAt  *time.Time
	Kind       *string
	Client     *string
	LastSeenAt *time.Time
}

// DevicesFor lists one account's devices, oldest first, revoked ones included.
//
// SCOPED BY THE CALLER'S OWN id, WHICH IS NOT A PARAMETER THE REQUEST SUPPLIES.
// The route reads it from the credential; nothing a caller sends chooses whose
// devices come back. That is the difference between a self-service surface and
// an admin one, and it is enforced here rather than in a handler for the reason
// Authenticate's own comment gives: a rule enforced in a handler is a rule
// enforced in two of three handlers a quarter from now.
//
// REVOKED ROWS ARE RETURNED. A device row is never deleted — revocation is a
// column precisely so "was this device ever revoked, and when?" survives — so
// filtering them here would discard the history the column exists to keep, and
// the wire's own Device description says a client renders them rather than
// omitting them.
func (s *Store) DevicesFor(ctx context.Context, userID uuid.UUID) ([]DeviceRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, created_at, revoked_at, kind, client, last_seen_at
		  FROM devices
		 WHERE user_id = $1
		 ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: devices for: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DeviceRow, error) {
		var d DeviceRow
		err := r.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.RevokedAt, &d.Kind, &d.Client, &d.LastSeenAt)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: devices for: collect: %w", err)
	}
	return out, nil
}

// RevokeOwnDevice is RevokeDevice scoped to one account: a person revoking
// their own phone.
//
// THE OWNERSHIP PREDICATE IS IN THE WRITE, NOT IN A HANDLER. RevokeDevice takes
// a device id alone and is the ADMINISTRATIVE revoke — R6's Deprovision fans
// out over somebody else's devices and must, so that shape is correct and stays.
// What must not happen is a self-service route over it, because a device id is
// all anyone would need to revoke a stranger's phone. Scoping it here means the
// authorization cannot be forgotten by a second caller.
//
// NOT YOURS, UNKNOWN, AND ALREADY REVOKED ARE ONE ANSWER — false, with no error
// — and that is deliberate rather than lazy. Distinguishing them would turn this
// route into an oracle for which device ids exist on other accounts, which is
// the same reasoning CANT-28 gives for one refusal shape on the credential
// routes. It also keeps R6's idempotence: a retry finding its work done is
// success.
func (s *Store) RevokeOwnDevice(ctx context.Context, userID, deviceID uuid.UUID) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var revoked uuid.UUID
	err = tx.QueryRow(ctx, `
		UPDATE devices SET revoked_at = now()
		 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
		 RETURNING id`, deviceID, userID).Scan(&revoked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: revoke own device: %w", err)
	}

	if err := publishRevocation(ctx, tx, deviceID); err != nil {
		return false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit: %w", err)
	}
	s.logger.InfoContext(ctx, "device revoked by its owner", "device_id", deviceID, "user_id", userID)
	return true, nil
}

// MaxDeviceClientBytes bounds the short label an install gives itself. The same
// number as 0016's CHECK, and refused here first so an over-long label is a 400
// and not a constraint violation.
const MaxDeviceClientBytes = 64

// The ways an own-device PATCH is refused as a malformed request. Each is the
// caller's own mistake, so each is a 400 and none says anything about whether a
// device exists.
var (
	// ErrDevicePatchEmpty is a PATCH that names no field.
	ErrDevicePatchEmpty = errors.New("store: device patch names no field")
	// ErrDeviceKindInvalid is a kind outside web, android and desktop.
	ErrDeviceKindInvalid = errors.New("store: device kind is not web, android or desktop")
	// ErrDeviceClientInvalid is an empty client label or one over
	// MaxDeviceClientBytes.
	ErrDeviceClientInvalid = errors.New("store: device client must be 1 to 64 bytes")
)

// DevicePatch is the own-device PATCH. A nil field is left as it is, and there
// is no way to say "clear": a PATCH never removes a kind or client once
// reported.
type DevicePatch struct {
	Name   *string
	Kind   *string
	Client *string
}

// UpdateOwnDevice renames the caller's own device and records the kind and
// client it reports, CANT-394.
//
// THE OWNERSHIP PREDICATE IS IN THE WRITE, on RevokeOwnDevice's reasoning:
// `user_id = $` sits in the WHERE clause so no second caller can forget it.
// NOT YOURS, UNKNOWN AND REVOKED ARE ONE ANSWER — false with no error — for the
// same reason, and a revoked device is not updated: a dead credential has no
// business editing its row. Validation errors are returned before the pool is
// touched, so they too say nothing about which ids exist.
//
// Absent fields are left unchanged through COALESCE; since a nil never clears,
// the statement cannot null a column.
func (s *Store) UpdateOwnDevice(ctx context.Context, userID, deviceID uuid.UUID, p DevicePatch) (bool, error) {
	if p.Name == nil && p.Kind == nil && p.Client == nil {
		return false, ErrDevicePatchEmpty
	}
	if p.Name != nil && (*p.Name == "" || len(*p.Name) > MaxDeviceNameBytes) {
		return false, ErrDeviceNameRequired
	}
	if p.Kind != nil {
		switch *p.Kind {
		case "web", "android", "desktop":
		default:
			return false, ErrDeviceKindInvalid
		}
	}
	if p.Client != nil && (*p.Client == "" || len(*p.Client) > MaxDeviceClientBytes) {
		return false, ErrDeviceClientInvalid
	}

	var id uuid.UUID
	err := s.pool.QueryRow(ctx, `
		UPDATE devices
		   SET name   = COALESCE($3, name),
		       kind   = COALESCE($4, kind),
		       client = COALESCE($5, client)
		 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
		 RETURNING id`, deviceID, userID, p.Name, p.Kind, p.Client).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: update own device: %w", err)
	}
	return true, nil
}
