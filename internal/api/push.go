package api

// CANT-51 — `PUT /push-token` and `DELETE /push-token`: the calling device says
// where to be woken. The device is the credential's own, never a request field,
// so one device cannot set another's.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
)

// maxPushTokenBody fits the longest token the store takes, and its JSON.
const maxPushTokenBody = 8 << 10

// pushCaller resolves the caller and requires a device: a bot has none and
// nothing to wake.
func pushCaller(d Deps, w http.ResponseWriter, r *http.Request) (store.Caller, bool) {
	caller, ok := d.Caller(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
		return caller, false
	}
	if caller.DeviceID == uuid.Nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "this credential has no device"})
		return caller, false
	}
	return caller, true
}

func setPushTokenHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := pushCaller(d, w, r)
		if !ok {
			return
		}
		var req wire.PushTokenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPushTokenBody)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "push token request is not a valid PushTokenRequest"})
			return
		}
		set, err := d.SetPushToken(r.Context(), caller.UserID, caller.DeviceID, req.Token)
		switch {
		case errors.Is(err, store.ErrPushTokenInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "token must be 1 to 4096 bytes"})
			return
		case err != nil:
			d.Logger.ErrorContext(r.Context(), "push token registration failed",
				"viewer_id", caller.UserID, "device_id", caller.DeviceID, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "push token registration failed"))
			return
		}
		d.Logger.InfoContext(r.Context(), "push token registered",
			"viewer_id", caller.UserID, "device_id", caller.DeviceID, "changed", set)
		w.WriteHeader(http.StatusNoContent)
	}
}

func clearPushTokenHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := pushCaller(d, w, r)
		if !ok {
			return
		}
		if err := d.ClearPushToken(r.Context(), caller.UserID, caller.DeviceID); err != nil {
			d.Logger.ErrorContext(r.Context(), "push token removal failed",
				"viewer_id", caller.UserID, "device_id", caller.DeviceID, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "push token removal failed"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
