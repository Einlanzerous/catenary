package store

// CANT-471 — the enrollment token a person can type (CANT-448's plan).

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// lookAlikes is what an enrollment token may not contain. Written out here rather
// than derived from enrollmentAlphabet, so the tests are not checking the draw
// against itself.
const lookAlikes = "Oo0Il1-_"

const base64urlAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

// ALPHABET and UNIFORM.
func TestEnrollmentTokensAreDrawnEvenlyFromTheReducedAlphabet(t *testing.T) {
	const draws = 20000
	counts := map[rune]int{}
	for range draws {
		plaintext, hash, err := MintEnrollmentToken()
		if err != nil {
			t.Fatalf("MintEnrollmentToken: %v", err)
		}
		if !base64urlToken.MatchString(plaintext) {
			t.Fatalf("token %q does not match the wire schema's Token pattern", plaintext)
		}
		if strings.ContainsAny(plaintext, lookAlikes) {
			t.Fatalf("token %q contains one of %q", plaintext, lookAlikes)
		}
		if !tokensEqual(hash, HashToken(plaintext)) {
			t.Fatalf("the returned hash is not the hash of %q", plaintext)
		}
		for _, r := range plaintext {
			counts[r]++
		}
	}

	var want []rune
	for _, r := range base64urlAlphabet {
		if !strings.ContainsRune(lookAlikes, r) {
			want = append(want, r)
		}
	}
	if len(want) != 56 || len(counts) != len(want) {
		t.Fatalf("%d symbols appeared and %d were expected, want 56 of each", len(counts), len(want))
	}

	// 5% of the mean is about six standard deviations for a fair draw over this
	// many characters. A byte taken modulo 56 is 9% over or 12% under.
	mean := float64(draws*43) / float64(len(want))
	for _, r := range want {
		if off := (float64(counts[r]) - mean) / mean; off < -0.05 || off > 0.05 {
			t.Errorf("%q appeared %d times, %+.1f%% off the mean of %.0f", r, counts[r], off*100, mean)
		}
	}
}

// EVERY MINT: the four paths that write an enrollment token.
func TestEveryEnrollmentMintPathLeavesOutTheLookAlikes(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())

	// check mints 20 times and redeems the last one, which is the only one of a
	// person's that is still redeemable.
	check := func(path string, mint func(i int) (IssuedToken, error)) {
		t.Helper()
		var last string
		for i := range 20 {
			issued, err := mint(i)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if strings.ContainsAny(issued.Plaintext, lookAlikes) {
				t.Errorf("%s returned %q, which contains one of %q", path, issued.Plaintext, lookAlikes)
			}
			last = issued.Plaintext
		}
		if _, err := st.RedeemEnrollment(ctx, last, path); err != nil {
			t.Errorf("%s: the last token does not redeem: %v", path, err)
		}
	}

	ada := mkUser(ctx, t, pool, "ada")
	check("IssueEnrollmentToken", func(int) (IssuedToken, error) {
		return st.IssueEnrollmentToken(ctx, ada)
	})

	check("EnsurePerson, new", func(i int) (IssuedToken, error) {
		ep, err := st.EnsurePerson(ctx, "new-"+uuid.NewString()+"@example.com", "New")
		if err == nil && ep.Outcome != PersonCreated {
			t.Fatalf("call %d: outcome = %q, want %q", i, ep.Outcome, PersonCreated)
		}
		return ep.Token, err
	})

	if _, err := st.EnsurePerson(ctx, "grace@example.com", "Grace"); err != nil {
		t.Fatalf("create the existing person: %v", err)
	}
	check("EnsurePerson, existing", func(i int) (IssuedToken, error) {
		ep, err := st.EnsurePerson(ctx, "grace@example.com", "Grace")
		if err == nil && ep.Outcome != PersonExisting {
			t.Fatalf("call %d: outcome = %q, want %q", i, ep.Outcome, PersonExisting)
		}
		return ep.Token, err
	})

	linus := mkUser(ctx, t, pool, "linus")
	first, err := st.IssueEnrollmentToken(ctx, linus)
	if err != nil {
		t.Fatal(err)
	}
	device, err := st.RedeemEnrollment(ctx, first.Plaintext, "first device")
	if err != nil {
		t.Fatal(err)
	}
	caller := Caller{UserID: device.UserID, DeviceID: device.DeviceID, Kind: "person"}
	check("MintDeviceEnrollment", func(int) (IssuedToken, error) {
		return st.MintDeviceEnrollment(ctx, caller)
	})
}

// ISSUED TOKENS: redemption looks a token up by its hash, so one issued from the
// whole alphabet before CANT-448 is still good.
func TestAnEnrollmentTokenWithLookAlikesStillRedeems(t *testing.T) {
	ctx, pool := freshDB(t)
	st := New(pool, DefaultLimits(), discardLogger())
	user := mkUser(ctx, t, pool, "ada")

	const issuedEarlier = "FIXTURE-issued_before_CANT-448_Oo0Il1_xxxxx"
	for _, r := range lookAlikes {
		if !strings.ContainsRune(issuedEarlier, r) {
			t.Fatalf("the fixture lacks %q, so it does not show that one redeems", r)
		}
	}
	if !base64urlToken.MatchString(issuedEarlier) {
		t.Fatalf("the fixture %q is not token-shaped", issuedEarlier)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO enrollment_tokens (id, user_id, token_hash, expires_at)
		VALUES ($1, $2, $3, now() + interval '7 days')`, uuid.New(), user, HashToken(issuedEarlier)); err != nil {
		t.Fatalf("insert: %v", err)
	}

	got, err := st.RedeemEnrollment(ctx, issuedEarlier, "Pixel 8 Pro")
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	if got.UserID != user {
		t.Errorf("redeemed as %s, want %s", got.UserID, user)
	}
}
