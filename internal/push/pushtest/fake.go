// Package pushtest is a fake of the two Google endpoints a wake goes through:
// the service-account token exchange and FCM's messages:send. It verifies the
// signed assertion and the bearer token, so a test that passes against it has
// exercised both, and it keeps every send's body verbatim.
package pushtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// ProjectID is the fake account's project.
const ProjectID = "catenary-fake"

// Fake is a running fake. Close it.
type Fake struct {
	Server *httptest.Server
	// Credential is the base64 service-account JSON to configure a sender with.
	Credential string

	key *rsa.PrivateKey

	mu           sync.Mutex
	issued       int
	live         string
	sends        []Send
	unregistered map[string]bool
}

// Send is one accepted or refused messages:send body.
type Send struct {
	Token string
	Body  []byte
}

// New starts a fake with a freshly generated key.
func New() (*Fake, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	f := &Fake{key: key, unregistered: map[string]bool{}}
	f.Server = httptest.NewServer(f)
	raw, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   ProjectID,
		"client_email": "sender@catenary-fake.invalid",
		"token_uri":    f.Server.URL + "/token",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		return nil, err
	}
	f.Credential = base64.StdEncoding.EncodeToString(raw)
	return f, nil
}

// Close stops the server.
func (f *Fake) Close() { f.Server.Close() }

// Unregister makes every later send to token answer UNREGISTERED.
func (f *Fake) Unregister(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unregistered[token] = true
}

// Expire makes the access token issued last stop being accepted.
func (f *Fake) Expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live = ""
}

// Sends is every send received with a good access token, in order.
func (f *Fake) Sends() []Send {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Send(nil), f.sends...)
}

// Issued is how many access tokens were exchanged.
func (f *Fake) Issued() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issued
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/token":
		f.exchange(w, r)
	case r.URL.Path == "/v1/projects/"+ProjectID+"/messages:send":
		f.send(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *Fake) exchange(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(r.PostFormValue("assertion"), ".")
	if len(parts) != 3 {
		http.Error(w, "no assertion", http.StatusBadRequest)
		return
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	f.issued++
	f.live = "access-" + strconv.Itoa(f.issued)
	live := f.live
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": live, "expires_in": 3600})
}

func (f *Fake) send(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Message struct {
			Token string `json:"token"`
		} `json:"message"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live == "" || r.Header.Get("Authorization") != "Bearer "+f.live {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.sends = append(f.sends, Send{Token: req.Message.Token, Body: body})
	if f.unregistered[req.Message.Token] {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"status":"NOT_FOUND","details":[{"errorCode":"UNREGISTERED"}]}}`)
		return
	}
	_, _ = io.WriteString(w, `{"name":"projects/`+ProjectID+`/messages/1"}`)
}
