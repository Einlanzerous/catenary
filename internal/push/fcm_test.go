package push_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/magos/catenary/internal/push"
	"github.com/magos/catenary/internal/push/pushtest"
)

func sender(t *testing.T) (*pushtest.Fake, *push.Sender) {
	t.Helper()
	f, err := pushtest.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	a, err := push.ParseAccount(f.Credential)
	if err != nil {
		t.Fatal(err)
	}
	return f, push.NewSenderAt(a, f.Server.URL, nil)
}

// The whole request is compared, not searched: a field added to the payload is
// a field that reaches Google, and this is what notices it.
func TestAWakeIsDataOnlyHighPriorityAndCarriesNothing(t *testing.T) {
	f, s := sender(t)
	if err := s.Wake(context.Background(), "device-token"); err != nil {
		t.Fatal(err)
	}
	sends := f.Sends()
	if len(sends) != 1 {
		t.Fatalf("sends = %d, want 1", len(sends))
	}
	var got any
	if err := json.Unmarshal(sends[0].Body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"message": map[string]any{
		"token":   "device-token",
		"data":    map[string]any{"type": "wake"},
		"android": map[string]any{"priority": "HIGH", "collapse_key": "wake"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body = %s", sends[0].Body)
	}
}

func TestTheAccessTokenIsReusedAndReplacedAfterA401(t *testing.T) {
	f, s := sender(t)
	ctx := context.Background()
	for range 3 {
		if err := s.Wake(ctx, "t"); err != nil {
			t.Fatal(err)
		}
	}
	if f.Issued() != 1 {
		t.Fatalf("exchanges = %d, want 1", f.Issued())
	}
	f.Expire()
	if err := s.Wake(ctx, "t"); err != nil {
		t.Fatal(err)
	}
	if f.Issued() != 2 || len(f.Sends()) != 4 {
		t.Errorf("exchanges = %d, sends = %d; want 2 and 4", f.Issued(), len(f.Sends()))
	}
}

func TestADeadTokenIsReportedAsUnregistered(t *testing.T) {
	f, s := sender(t)
	f.Unregister("gone")
	if err := s.Wake(context.Background(), "gone"); !errors.Is(err, push.ErrUnregistered) {
		t.Errorf("err = %v, want ErrUnregistered", err)
	}
}

func TestParseAccountRefusesWithoutQuotingTheInput(t *testing.T) {
	const marker = "MARKER-not-a-real-key"
	for name, in := range map[string]string{
		"not base64": "%%%" + marker,
		"not json":   base64.StdEncoding.EncodeToString([]byte(marker)),
		"no fields":  base64.StdEncoding.EncodeToString([]byte(`{"private_key":"` + marker + `"}`)),
		"bad key": base64.StdEncoding.EncodeToString([]byte(
			`{"type":"service_account","project_id":"p","client_email":"e","token_uri":"u","private_key":"` + marker + `"}`)),
	} {
		_, err := push.ParseAccount(in)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), in) {
			t.Errorf("%s: the refusal quotes the input: %v", name, err)
		}
	}
}
