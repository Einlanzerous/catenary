package main

// CANT-53: muting through the real router reaches the next /sync and stops the
// wakes, for the caller alone.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/wire"
)

func TestMutingIsPerMemberAndHonouredByTheServer(t *testing.T) {
	ctx, pool, st, h := authFixture(t)
	ada := mkUser(ctx, t, pool, "ada", "Ada Lovelace")
	theo := mkUser(ctx, t, pool, "theo", "Theo")
	room := mkGroup(ctx, t, pool, "Operations", ada, theo)
	elsewhere := mkGroup(ctx, t, pool, "Elsewhere", theo)

	enroll := func(user uuid.UUID, push string) string {
		issued, err := st.IssueEnrollmentToken(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		dev := enrollDevice(t, h, issued.Plaintext, "Phone")
		if _, err := st.SetPushToken(ctx, user, uuid.MustParse(string(dev.DeviceID)), push); err != nil {
			t.Fatal(err)
		}
		return string(dev.AccessToken)
	}
	adaToken := enroll(ada, "ada-phone")
	theoToken := enroll(theo, "theo-phone")

	put := func(conv uuid.UUID, token, body string) int {
		req := httptest.NewRequest(http.MethodPut, "/conversations/"+conv.String()+"/mute", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		code, _ := do(t, h, req)
		return code
	}
	sync := func(token string, after int64) wire.SyncResponse {
		t.Helper()
		code, body := do(t, h, authed(t, http.MethodGet, "/sync?after="+strconv.FormatInt(after, 10), token))
		if code != http.StatusOK {
			t.Fatalf("sync = %d: %s", code, body)
		}
		var page wire.SyncResponse
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	muted := func(page wire.SyncResponse) (bool, bool) {
		for _, c := range page.Conversations {
			if string(c.ID) == room.String() {
				return c.Muted != nil && *c.Muted, true
			}
		}
		return false, false
	}
	woken := func(conv uuid.UUID, author uuid.UUID) []string {
		t.Helper()
		sent := send(ctx, t, st, conv, author, "hello")
		tokens, err := st.PushTokensForMessage(ctx, conv, sent.Seq)
		if err != nil {
			t.Fatal(err)
		}
		return tokens
	}

	if got := woken(room, ada); len(got) != 1 || got[0] != "theo-phone" {
		t.Fatalf("woken before muting = %v", got)
	}
	cursor := int64(sync(theoToken, 0).LogSeq)

	if code := put(room, theoToken, `{"muted":true}`); code != http.StatusNoContent {
		t.Fatalf("mute = %d", code)
	}
	if m, served := muted(sync(theoToken, cursor)); !served || !m {
		t.Errorf("theo's next page: served %t muted %t, want both", served, m)
	}
	if m, _ := muted(sync(adaToken, 0)); m {
		t.Error("theo's mute shows on ada's conversation")
	}
	if got := woken(room, ada); len(got) != 0 {
		t.Errorf("woken while muted = %v", got)
	}
	if got := woken(room, theo); len(got) != 1 || got[0] != "ada-phone" {
		t.Errorf("the other member stopped being woken: %v", got)
	}
	if code := put(room, theoToken, `{"muted":false}`); code != http.StatusNoContent {
		t.Fatalf("unmute = %d", code)
	}
	if got := woken(room, ada); len(got) != 1 {
		t.Errorf("woken after unmuting = %v", got)
	}

	for name, tc := range map[string]struct{ got, want int }{
		"not a member":  {put(elsewhere, adaToken, `{"muted":true}`), http.StatusForbidden},
		"no such room":  {put(uuid.New(), adaToken, `{"muted":true}`), http.StatusForbidden},
		"no body field": {put(room, adaToken, `{}`), http.StatusBadRequest},
		"no credential": {put(room, "", `{"muted":true}`), http.StatusUnauthorized},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", name, tc.got, tc.want)
		}
	}
}
