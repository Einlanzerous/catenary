// Package push sends Catenary's wakes through Firebase Cloud Messaging.
//
// A WAKE CARRIES NOTHING. The only thing this package can send is the fixed
// data message in wakeData: no message, no conversation, no sender, no count.
// The woken client fetches what happened over /sync, so message content never
// passes through Google (R2, D1).
//
// The HTTP v1 API and the service-account token exchange are spoken directly,
// with the standard library: the two requests are small and the Firebase SDK
// is a large dependency to take for them.
package push

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is FCM's HTTP v1 endpoint.
	DefaultBaseURL = "https://fcm.googleapis.com"

	scope = "https://www.googleapis.com/auth/firebase.messaging"

	requestTimeout = 10 * time.Second
	maxReply       = 64 << 10
)

// wakeData is the whole payload of a wake.
var wakeData = map[string]string{"type": "wake"}

// ErrUnregistered means no install holds this token any more, so it can be
// forgotten.
var ErrUnregistered = errors.New("push: the registration token is no longer registered")

// Account is a parsed Firebase service account. It holds a private key and is
// never logged.
type Account struct {
	ProjectID   string
	ClientEmail string
	TokenURI    string
	key         *rsa.PrivateKey
}

// ParseAccount reads the service-account JSON as the Firebase console issues
// it, base64-encoded. No error here quotes the input.
func ParseAccount(encoded string) (*Account, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, errors.New("push: the service account is not base64")
	}
	var f struct {
		Type        string `json:"type"`
		ProjectID   string `json:"project_id"`
		ClientEmail string `json:"client_email"`
		TokenURI    string `json:"token_uri"`
		PrivateKey  string `json:"private_key"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, errors.New("push: the service account is not JSON")
	}
	if f.Type != "service_account" || f.ProjectID == "" || f.ClientEmail == "" || f.TokenURI == "" {
		return nil, errors.New("push: the service account is missing type, project_id, client_email or token_uri")
	}
	block, _ := pem.Decode([]byte(f.PrivateKey))
	if block == nil {
		return nil, errors.New("push: the service account's private_key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("push: the service account's private_key does not parse")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("push: the service account's private_key is not RSA")
	}
	return &Account{ProjectID: f.ProjectID, ClientEmail: f.ClientEmail, TokenURI: f.TokenURI, key: key}, nil
}

// Sender sends wakes for one Firebase project.
type Sender struct {
	account *Account
	baseURL string
	client  *http.Client
	now     func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

// NewSender sends to DefaultBaseURL.
func NewSender(a *Account) *Sender { return NewSenderAt(a, DefaultBaseURL, nil) }

// NewSenderAt is NewSender against another endpoint, which is how a test or a
// rig points it at a fake. The token exchange goes to the account's token_uri.
func NewSenderAt(a *Account, baseURL string, client *http.Client) *Sender {
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}
	return &Sender{account: a, baseURL: strings.TrimRight(baseURL, "/"), client: client, now: time.Now}
}

// Wake sends one data-only, high-priority wake to a registration token.
//
// Data-only, because a `notification` message is drawn by the system and may
// never run the app's handler. collapse_key makes wakes queued for an offline
// device into one, which loses nothing: a wake says only "go and look".
func (s *Sender) Wake(ctx context.Context, token string) error {
	body, err := json.Marshal(map[string]any{"message": map[string]any{
		"token":   token,
		"data":    wakeData,
		"android": map[string]any{"priority": "HIGH", "collapse_key": "wake"},
	}})
	if err != nil {
		return fmt.Errorf("push: %w", err)
	}
	endpoint := s.baseURL + "/v1/projects/" + url.PathEscape(s.account.ProjectID) + "/messages:send"

	// A 401 is retried once with a fresh access token; nothing else is retried
	// here.
	for attempt := 0; ; attempt++ {
		access, err := s.accessToken(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("push: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Content-Type", "application/json")
		status, reply, err := s.do(req)
		if err != nil {
			return fmt.Errorf("push: send: %w", err)
		}
		switch {
		case status == http.StatusOK:
			return nil
		case status == http.StatusUnauthorized && attempt == 0:
			s.drop(access)
			continue
		}
		return refusal(status, reply)
	}
}

// refusal reads FCM's error body. UNREGISTERED is the one answer that says the
// token itself is dead; everything else is reported and the token kept, since
// an INVALID_ARGUMENT can as easily be this server's own request.
func refusal(status int, reply []byte) error {
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(reply, &e)
	code := e.Error.Status
	for _, d := range e.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	if code == "UNREGISTERED" {
		return ErrUnregistered
	}
	return fmt.Errorf("push: send refused: %d %s", status, code)
}

func (s *Sender) do(req *http.Request) (int, []byte, error) {
	res, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	reply, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	if err != nil {
		return 0, nil, err
	}
	return res.StatusCode, reply, nil
}

func (s *Sender) drop(access string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == access {
		s.token = ""
	}
}

// accessToken returns a cached OAuth2 token, exchanging a signed JWT for a new
// one a minute before the old one lapses.
func (s *Sender) accessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.token != "" && now.Before(s.expires) {
		return s.token, nil
	}
	assertion, err := s.assertion(now)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.account.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("push: token exchange: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, reply, err := s.do(req)
	if err != nil {
		return "", fmt.Errorf("push: token exchange: %w", err)
	}
	var got struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if status != http.StatusOK || json.Unmarshal(reply, &got) != nil || got.AccessToken == "" {
		return "", fmt.Errorf("push: token exchange refused: %d", status)
	}
	s.token, s.expires = got.AccessToken, now.Add(time.Duration(got.ExpiresIn)*time.Second-time.Minute)
	return s.token, nil
}

func (s *Sender) assertion(now time.Time) (string, error) {
	enc := func(v any) (string, error) {
		b, err := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b), err
	}
	header, err := enc(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", fmt.Errorf("push: %w", err)
	}
	claims, err := enc(map[string]any{
		"iss": s.account.ClientEmail, "scope": scope, "aud": s.account.TokenURI,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("push: %w", err)
	}
	signed := header + "." + claims
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.account.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("push: sign: %w", err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
