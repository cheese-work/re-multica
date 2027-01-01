package handler

import (
	"errors"
	"net/http"

	"github.com/multica-ai/multica/server/internal/service"
)

func writePATCancelError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, service.ErrPATCancelLimit):
		writeErrorCode(w, http.StatusTooManyRequests, "pat_cancel_limit", err.Error())
	case errors.Is(err, service.ErrPATCancelChat):
		writeErrorCode(w, http.StatusForbidden, "pat_cancel_chat_session_required", err.Error())
	case errors.Is(err, service.ErrPATCancelIdentity):
		writeErrorCode(w, http.StatusForbidden, "pat_cancel_identity_required", err.Error())
	default:
		return false
	}
	return true
}
