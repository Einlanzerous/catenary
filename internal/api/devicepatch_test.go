package api

// CANT-394 — PATCH /devices/{id}: the route's status mapping. Validation lives
// in the store and runs before the pool is touched, so a store built over no
// pool is enough to drive every 400 through the real function.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
)

func patchDevice(t *testing.T, d Deps, id, body string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPatch, "/devices/"+id, strings.NewReader(body))
	NewRouter(d).ServeHTTP(rec, req)
	return rec.Result().StatusCode
}

func patchDeps(changed bool) Deps {
	st := store.New(nil, store.DefaultLimits(), discardLogger())
	return Deps{
		Logger:   discardLogger(),
		CallerID: func(*http.Request) (uuid.UUID, bool) { return uuid.New(), true },
		UpdateOwnDevice: func(ctx context.Context, v, id uuid.UUID, p store.DevicePatch) (bool, error) {
			// Validation runs before the pool is touched; a valid patch never
			// reaches it here, the stub answers for the store.
			if p.Name == nil || *p.Name == "" || len(*p.Name) > store.MaxDeviceNameBytes ||
				p.Kind != nil || p.Client != nil {
				return st.UpdateOwnDevice(ctx, v, id, p)
			}
			return changed, nil
		},
	}
}

func TestPatchDeviceRefusesWhatEnrollmentRefusesAndMore(t *testing.T) {
	id := uuid.NewString()
	for name, body := range map[string]string{
		"no field":       `{}`,
		"empty name":     `{"name":""}`,
		"name over 128":  `{"name":"` + strings.Repeat("x", 129) + `"}`,
		"kind outside":   `{"kind":"ios"}`,
		"client over 64": `{"client":"` + strings.Repeat("x", 65) + `"}`,
		"not json":       `nope`,
	} {
		if got := patchDevice(t, patchDeps(true), id, body); got != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, got)
		}
	}
	if got := patchDevice(t, patchDeps(true), "not-a-uuid", `{"name":"x"}`); got != http.StatusBadRequest {
		t.Errorf("malformed id: status = %d, want 400", got)
	}
}

// Not yours, unknown and revoked all come back from the store as "no change".
func TestPatchDeviceAnswersTheSameWhetherOrNotAnythingChanged(t *testing.T) {
	for _, changed := range []bool{true, false} {
		if got := patchDevice(t, patchDeps(changed), uuid.NewString(), `{"name":"Pixel"}`); got != http.StatusNoContent {
			t.Errorf("changed=%v: status = %d, want 204", changed, got)
		}
	}
}

func TestPatchDeviceIsNotRegisteredWithoutItsSeam(t *testing.T) {
	d := patchDeps(true)
	d.UpdateOwnDevice = nil
	if got := patchDevice(t, d, uuid.NewString(), `{"name":"x"}`); got == http.StatusNoContent || got == http.StatusBadRequest {
		t.Errorf("status = %d without the seam, want the route absent", got)
	}
}
