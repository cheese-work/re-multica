package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"

	"github.com/google/uuid"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type EnvironmentScreens struct {
	Redis redis.UniversalClient
	local sync.Map // response topic -> buffered channel for the waiting request
}

func (h *Handler) IssueEnvironmentScreen(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	issue, ok := h.loadIssueForUserWithDescription(w, r, chi.URLParam(r, "id"), false)
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "environmentId"), "environment_id")
	if !ok {
		return
	}
	env, err := h.Queries.GetIssueEnvironment(r.Context(), db.GetIssueEnvironmentParams{
		ID: id, IssueID: issue.ID, WorkspaceID: issue.WorkspaceID,
	})
	if err != nil || env.Kind != protocol.EnvironmentKindAndroidScreen {
		writeError(w, http.StatusNotFound, "screen unavailable")
		return
	}
	if !h.requireActiveScreenTask(w, r, env.TaskID, issue.WorkspaceID) {
		return
	}
	if env.EndedAt.Valid || env.State != "running" {
		writeError(w, http.StatusNotFound, "screen unavailable")
		return
	}
	rt, ok := h.environmentRuntime(w, r, issue, env.RuntimeID, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), protocol.ScreenRequestTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	requestID := uuid.NewString()
	runtimeID := uuidToString(rt.ID)
	topic := screenResponseTopic(runtimeID, requestID)
	screens := h.EnvironmentScreens
	var receive func() []byte
	if screens.Redis != nil {
		sub := screens.Redis.Subscribe(ctx, topic)
		defer sub.Close()
		if _, err := sub.Receive(ctx); err != nil {
			writeError(w, http.StatusServiceUnavailable, "screen relay unavailable")
			return
		}
		results := sub.Channel(redis.WithChannelSize(1))
		receive = func() []byte {
			select {
			case msg, ok := <-results:
				if ok {
					return []byte(msg.Payload)
				}
			case <-ctx.Done():
			}
			return nil
		}
	} else {
		frame := make(chan []byte, 1)
		screens.local.Store(topic, frame)
		defer screens.local.Delete(topic)
		receive = func() []byte {
			select {
			case result := <-frame:
				return result
			case <-ctx.Done():
				return nil
			}
		}
	}
	remaining := time.Until(deadline).Milliseconds()
	if remaining <= 0 {
		writeError(w, http.StatusServiceUnavailable, "screen did not return a frame")
		return
	}
	h.requestDaemonPendingWork(runtimeID, fmt.Sprintf("%s/%s/%s/%s/%s/%d",
		protocol.PendingWorkKindScreen, requestID, uuidToString(issue.ID), uuidToString(env.TaskID), env.LocalKey, remaining))
	data := receive()
	if len(data) == 0 {
		h.requestDaemonPendingWork(runtimeID, protocol.PendingWorkKindScreen+"/cancel/"+requestID)
		if r.Context().Err() != nil {
			return
		}
		writeError(w, http.StatusServiceUnavailable, "screen did not return a frame")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	if _, ok := h.loadIssueForUserWithDescription(w, r, chi.URLParam(r, "id"), false); !ok {
		return
	}
	if !h.requireActiveScreenTask(w, r, env.TaskID, issue.WorkspaceID) {
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

func (h *Handler) requireActiveScreenTask(w http.ResponseWriter, r *http.Request, taskID, workspaceID pgtype.UUID) bool {
	task, err := h.Queries.GetAgentTaskStatus(r.Context(), taskID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusServiceUnavailable, "screen run unavailable")
		return false
	}
	if err != nil || task.WorkspaceID != workspaceID || !isActiveTaskStatus(task.Status) {
		writeError(w, http.StatusGone, "screen run ended")
		return false
	}
	return true
}

func (h *Handler) ReportEnvironmentScreen(w http.ResponseWriter, r *http.Request) {
	rt, ok := h.requireDaemonRuntimeAccess(w, r, chi.URLParam(r, "runtimeId"))
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "requestId"), "request_id")
	if !ok {
		return
	}
	var frame []byte
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*protocol.MaxScreenFrame)).Decode(&frame); err != nil ||
		len(frame) > protocol.MaxScreenFrame {
		writeError(w, http.StatusBadRequest, "invalid screen frame")
		return
	}
	topic := screenResponseTopic(uuidToString(rt.ID), uuidToString(id))
	screens := h.EnvironmentScreens
	if screens.Redis != nil {
		if err := screens.Redis.Publish(r.Context(), topic, frame).Err(); err != nil {
			writeError(w, http.StatusServiceUnavailable, "screen relay unavailable")
			return
		}
	} else if ch, ok := screens.local.Load(topic); ok {
		select {
		case ch.(chan []byte) <- frame:
		default:
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func screenResponseTopic(runtimeID, requestID string) string {
	return "multica:environment-screen:" + runtimeID + ":" + requestID
}
