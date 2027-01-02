package handler

import (
	"net/http"

	"github.com/multica-ai/multica/server/internal/service"
)

func writePATCancelError(w http.ResponseWriter, err error) bool {
	refusal := service.PATCancellationRefusal(err)
	switch refusal {
	case service.ErrPATCancelLimit:
		writeErrorCode(w, http.StatusTooManyRequests, "pat_cancel_limit", refusal.Error())
	case service.ErrPATCancelChat:
		writeErrorCode(w, http.StatusForbidden, "pat_cancel_chat_session_required", refusal.Error())
	case service.ErrPATCancelIdentity:
		writeErrorCode(w, http.StatusForbidden, "pat_cancel_identity_required", refusal.Error())
	default:
		return false
	}
	return true
}
