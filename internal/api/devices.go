package api

// CANT-117 — the self-service device surface: `GET /devices` and
// `POST /devices/{id}/revoke`.
//
// SELF-SERVICE, NOT ADMIN. Both routes act on the CALLER'S OWN account, and the
// account comes from the credential rather than from anything in the request —
// there is no user id in either path, query or body, so there is nothing for a
// caller to substitute. The admin surface is CANT-69's and lives behind
// Cloudflare Access, which CANT-32 keeps away from these endpoints entirely.
//
// THE OWNERSHIP CHECK IS IN THE STORE. store.RevokeOwnDevice carries the
// user_id in its WHERE clause; this file passes the caller's id and never
// decides anything. store.RevokeDevice — the unscoped administrative revoke
// R6's Deprovision needs — is deliberately not reachable from here.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
	"github.com/magos/catenary/internal/wireview"
)

// devicesHandler serves GET /devices: the caller's own devices, oldest first,
// revoked ones included.
//
// A BOT GETS AN EMPTY LIST RATHER THAN A REFUSAL. A bot has no device and never
// enrols one, so its account simply has nothing to list — which is a different
// thing from a caller who may not look, and the wire's own DeviceListResponse
// description says so. Nothing here special-cases it: the query is scoped by
// user id and a bot's returns no rows, which is the honest reason for the empty
// page rather than a branch that fakes one.
func devicesHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Where the mint route exists the whole Caller is needed, because
		// can_add_device is about the caller's kind; one authentication either
		// way.
		var viewer uuid.UUID
		var canAdd, ok bool
		if d.canMintEnrollment() {
			var caller store.Caller
			caller, ok = d.Caller(r)
			viewer, canAdd = caller.UserID, ok && !caller.IsBot()
		} else {
			viewer, ok = d.CallerID(r)
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}

		rows, err := d.Devices(r.Context(), viewer)
		if err != nil {
			d.Logger.ErrorContext(r.Context(), "device list failed", "viewer_id", viewer, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "device list failed"))
			return
		}
		page := wireview.DeviceList(rows)
		if canAdd {
			// Omitted rather than false when not: absent is what a server
			// without the route says, and means the same.
			page.CanAddDevice = &canAdd
		}
		writeJSON(w, http.StatusOK, page)
	}
}

// revokeDeviceHandler serves POST /devices/{id}/revoke.
//
// ONE ANSWER FOR NOT-YOURS, UNKNOWN AND ALREADY-REVOKED. The store returns
// false for all three and this returns 204 for all three, which is deliberate:
// telling them apart would make this route an oracle for which device ids exist
// on other accounts, and CANT-28 gives the same reasoning for the credential
// routes having one refusal shape. It also keeps the route idempotent, which is
// what a person double-tapping a button on a phone needs.
//
// 204 RATHER THAN THE DEVICE. There is nothing useful to return — the caller
// knows which device they revoked, and serving the row back would invite a
// client to render a revoked device from the response instead of re-reading the
// list that actually changed.
//
// REVOKING THE DEVICE YOU ARE CALLING FROM IS ALLOWED and is not special-cased.
// It is the "I am signed in on the phone I am about to lose" case, and the
// severance CANT-30 built will close this caller's own socket a moment later,
// which is correct.
func revokeDeviceHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		viewer, ok := d.CallerID(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}

		// A MALFORMED PATH SEGMENT IS A 400, the same rule messagesHandler and
		// syncHandler apply: the wire's error enum has no member for "your url
		// is unparseable", and `internal` would be a lie about whose fault it is.
		deviceID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is not a valid device id"})
			return
		}

		revoked, err := d.RevokeOwnDevice(r.Context(), viewer, deviceID)
		if err != nil {
			d.Logger.ErrorContext(r.Context(), "device revoke failed",
				"viewer_id", viewer, "device_id", deviceID, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "device revoke failed"))
			return
		}
		// Logged either way, at the level the outcome deserves: a revocation
		// that changed nothing is worth seeing when somebody is wondering why
		// their phone still works.
		d.Logger.InfoContext(r.Context(), "device revoke",
			"viewer_id", viewer, "device_id", deviceID, "changed", revoked)
		w.WriteHeader(http.StatusNoContent)
	}
}

// maxDevicePatchBody bounds a PATCH body; three short fields fit in a fraction.
const maxDevicePatchBody = 4 << 10

// patchDeviceHandler serves PATCH /devices/{id} (CANT-394): the install renames
// itself and reports its kind and client.
//
// THE SAME SINGLE ANSWER AS REVOKE. Not yours, unknown and revoked all return
// 204, so the route is no oracle for device ids on other accounts; the
// ownership predicate is in the store's WHERE clause. A malformed id, an empty
// body, an empty or over-long name, a kind outside the three, or a bad client
// label is a 400 with enrollment's message shape.
func patchDeviceHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		viewer, ok := d.CallerID(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}
		deviceID, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is not a valid device id"})
			return
		}
		var req wire.DevicePatchRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDevicePatchBody)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "device patch is not a valid DevicePatchRequest"})
			return
		}

		changed, err := d.UpdateOwnDevice(r.Context(), viewer, deviceID,
			store.DevicePatch{Name: req.Name, Kind: req.Kind, Client: req.Client})
		switch {
		case errors.Is(err, store.ErrDevicePatchEmpty):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "device patch must carry name, kind or client"})
			return
		case errors.Is(err, store.ErrDeviceNameRequired):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "name must be 1 to 128 bytes"})
			return
		case errors.Is(err, store.ErrDeviceKindInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "kind must be web, android or desktop"})
			return
		case errors.Is(err, store.ErrDeviceClientInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "client must be 1 to 64 bytes"})
			return
		case err != nil:
			d.Logger.ErrorContext(r.Context(), "device patch failed",
				"viewer_id", viewer, "device_id", deviceID, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "device patch failed"))
			return
		}
		d.Logger.InfoContext(r.Context(), "device report",
			"viewer_id", viewer, "device_id", deviceID, "changed", changed)
		w.WriteHeader(http.StatusNoContent)
	}
}

// revokeOtherDevicesHandler serves POST /devices/revoke-others (CANT-395):
// sign out everywhere else.
//
// THE ACCOUNT AND THE DEVICE TO KEEP COME FROM THE CREDENTIAL, via Deps.Caller.
// The request has no body that is read, so there is nothing to substitute. A bot
// has no device; the store answers 0 for it and touches nothing.
//
// 200 WITH THE COUNT, unlike the per-device revoke's 204, because the response
// is the one place a client learns how many devices were signed out. A client
// still renders its list from a fresh GET /devices, never from this number.
func revokeOtherDevicesHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := d.Caller(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}
		n, err := d.RevokeOtherDevices(r.Context(), caller.UserID, caller.DeviceID)
		if err != nil {
			d.Logger.ErrorContext(r.Context(), "revoke other devices failed",
				"viewer_id", caller.UserID, "device_id", caller.DeviceID, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "revoke other devices failed"))
			return
		}
		writeJSON(w, http.StatusOK, wire.DeviceRevokeOthersResponse{Revoked: n})
	}
}
