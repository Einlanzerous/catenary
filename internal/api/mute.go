package api

// CANT-53 — `PUT /conversations/{id}/mute`: the caller's own notifications for
// one conversation.

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/magos/catenary/internal/store"
	"github.com/magos/catenary/internal/wire"
)

func muteHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := d.Caller(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
			return
		}
		conv, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is not a valid conversation id"})
			return
		}
		var req wire.ConversationMuteRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "request body is not a valid ConversationMuteRequest"})
			return
		}
		switch err := d.SetMuted(r.Context(), conv, caller.UserID, req.Muted); {
		case errors.Is(err, store.ErrNotAMember):
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "not_a_member"})
		case err != nil:
			d.Logger.ErrorContext(r.Context(), "mute failed",
				"viewer_id", caller.UserID, "conversation_id", conv, "error", err)
			writeJSON(w, http.StatusInternalServerError, serverError(err, "mute failed"))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
