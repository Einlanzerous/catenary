package main

// CANT-397 — the Dart client's device calls against a real server: list (with
// and without kind, client and last seen), rename, report, revoke and
// revoke-others each round-trip, and a call that fails changes nothing in the
// held list. The Dart half of CANT-365's `A revoke or revoke-all shows its
// result from a re-read`: every `shown` answer below is a re-read of GET
// /devices, and the staleness step proves the book is not edited from a
// mutation's answer, because the server's state moves under it and the held
// list does not until a read.
//
// Gated as the rest of the Dart cohort is (CATENARY_TEST_DATABASE_URL and
// CATENARY_DART_DRIVER). The six commands are Dart-only: driver.ts has no
// counterpart.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/wire"
)

func TestTheDartDriverRunsTheDeviceCalls(t *testing.T) {
	exe := dartDriverExe(t)
	h := startLocalServer(t, soakDBFixture(t))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	owner := uuid.New()
	if err := insertUser(ctx, h.pool, owner, "dart-devices", "dart-devices"); err != nil {
		t.Fatal(err)
	}
	var devs [4]wire.EnrollResponse
	for i := range devs {
		e, err := h.enroll(ctx, i, owner, fmt.Sprintf("device %d", i))
		if err != nil {
			t.Fatal(err)
		}
		devs[i] = e
	}
	me, second, third, fourth := devs[0], devs[1], devs[2], devs[3]

	cfg := tsDriverConfig{Script: exe, Native: true, BaseURL: h.baseURL}
	cfg.enrolled(me)
	d, err := newTSDriver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Kill)

	type answer struct {
		Outcome string        `json:"outcome"`
		Revoked *int          `json:"revoked"`
		Loaded  bool          `json:"loaded"`
		Devices []wire.Device `json:"devices"`
	}
	do := func(cmd string, args any) answer {
		t.Helper()
		var a answer
		if err := d.call(ctx, cmd, args, &a); err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return a
	}
	byID := func(a answer, id wire.Uuid) wire.Device {
		t.Helper()
		for _, x := range a.Devices {
			if x.ID == id {
				return x
			}
		}
		t.Fatalf("device %s is not in the held list %+v", id, a.Devices)
		return wire.Device{}
	}
	credential := func(e wire.EnrollResponse) map[string]any {
		return map[string]any{"baseUrl": h.baseURL, "credential": map[string]any{"userId": e.UserID, "deviceId": e.DeviceID, "accessToken": e.AccessToken}}
	}

	var de *tsDriverError
	if err := d.call(ctx, "devices", nil, nil); !errors.As(err, &de) || de.Kind != "NotStarted" {
		t.Fatalf("devices before devicesOpen = %v, want NotStarted", err)
	}
	do("devicesOpen", credential(me))

	// LIST, never reported: the optional fields are simply absent.
	first := do("devices", nil)
	if first.Outcome != "shown" || !first.Loaded || len(first.Devices) != 4 {
		t.Fatalf("first read = %+v, want four devices shown", first)
	}
	for _, e := range []wire.EnrollResponse{second, third, fourth} {
		x := byID(first, e.DeviceID)
		if x.Kind != nil || x.Client != nil || x.LastSeenAt != nil || x.RevokedAt != nil {
			t.Fatalf("a device that never reported = %+v, want kind, client, last seen and revoked all absent", x)
		}
	}

	// REPORT, then LIST with them: this device's kind and client are back.
	rep := do("deviceReport", map[string]any{"id": me.DeviceID, "kind": "android", "client": "CATENARY 0.9"})
	if x := byID(rep, me.DeviceID); rep.Outcome != "shown" || x.Kind == nil || *x.Kind != wire.DeviceKindAndroid || x.Client == nil || *x.Client != "CATENARY 0.9" {
		t.Fatalf("after report = %+v, want android and CATENARY 0.9", rep)
	}
	if x := byID(rep, second.DeviceID); x.Kind != nil || x.Client != nil {
		t.Fatalf("another device picked up %+v from this one's report", x)
	}
	// This device authenticated to make those calls, so a re-read has seen it.
	// The server writes last_seen_at off the request path, so a read made at
	// once may precede it; the others never authenticated and stay absent.
	var seen answer
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if seen = do("devices", nil); byID(seen, me.DeviceID).LastSeenAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the calling device has no last_seen_at after authenticating: %+v", byID(seen, me.DeviceID))
		}
	}
	if x := byID(seen, second.DeviceID); x.LastSeenAt != nil {
		t.Errorf("a device that never authenticated has last_seen_at %v", *x.LastSeenAt)
	}

	// RENAME.
	ren := do("deviceRename", map[string]any{"id": second.DeviceID, "name": "the laptop"})
	if x := byID(ren, second.DeviceID); ren.Outcome != "shown" || x.Name != "the laptop" {
		t.Fatalf("after rename = %+v, want the laptop", ren)
	}

	// A FAILED CALL CHANGES NOTHING. The server's state moves under the held
	// list first (the third device is revoked out of band), so a list edited
	// from anything but a read would show it; the held one must not. The
	// failures are an empty name and an id that is no id.
	if _, err := h.pool.Exec(ctx, `UPDATE devices SET revoked_at = now() WHERE id = $1`, third.DeviceID); err != nil {
		t.Fatal(err)
	}
	failures := []struct {
		name string
		a    answer
	}{
		{"empty rename", do("deviceRename", map[string]any{"id": second.DeviceID, "name": ""})},
		{"bad id", do("deviceRevoke", map[string]any{"id": "not-a-device-id"})},
	}
	for _, f := range failures {
		if f.a.Outcome != "refused:400" {
			t.Fatalf("%s outcome = %q, want refused:400", f.name, f.a.Outcome)
		}
		if !reflect.DeepEqual(f.a.Devices, ren.Devices) {
			t.Fatalf("%s changed the held list:\n got %+v\nwant %+v", f.name, f.a.Devices, ren.Devices)
		}
	}
	if x := byID(ren, third.DeviceID); x.RevokedAt != nil {
		t.Fatal("test setup: the held list already knew about the out-of-band revoke")
	}

	// REVOKE, from a re-read: the third's revocation, which the 204 did not
	// carry, is in the answer, and so is the one asked for.
	rev := do("deviceRevoke", map[string]any{"id": second.DeviceID})
	if rev.Outcome != "shown" || byID(rev, second.DeviceID).RevokedAt == nil || byID(rev, third.DeviceID).RevokedAt == nil || byID(rev, me.DeviceID).RevokedAt != nil {
		t.Fatalf("after revoke = %+v, want the second and third revoked and this device live", rev)
	}

	// REVOKE-OTHERS: the fourth is the only live one but this device; the
	// server's count is for a sentence and the list is the re-read.
	others := do("deviceRevokeOthers", nil)
	if others.Outcome != "shown" || others.Revoked == nil || *others.Revoked != 1 || byID(others, fourth.DeviceID).RevokedAt == nil || byID(others, me.DeviceID).RevokedAt != nil {
		t.Fatalf("after revoke-others = %+v, want one revoked (the fourth) and this device live", others)
	}
	if again := do("deviceRevokeOthers", nil); again.Outcome != "shown" || again.Revoked == nil || *again.Revoked != 0 {
		t.Fatalf("revoke-others again = %+v, want 0 revoked", again)
	}

	// The revoked fourth device's credential is no credential: a book over it
	// cannot read, and holds nothing.
	do("devicesOpen", credential(fourth))
	if dead := do("devices", nil); dead.Outcome != "unreachable" || dead.Loaded || len(dead.Devices) != 0 {
		t.Fatalf("a revoked device's read = %+v, want unreachable with nothing held", dead)
	}
}
