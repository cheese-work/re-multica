package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// scopedTaskMessage selects transcript frames with a workspace role
// audience and frames whose tool details have a separate agent audience.
func scopedTaskMessage(e events.Event) (protocol.TaskMessagePayload, bool) {
	if e.Type != protocol.EventTaskMessage {
		return protocol.TaskMessagePayload{}, false
	}
	payload, ok := e.Payload.(protocol.TaskMessagePayload)
	if !ok {
		return protocol.TaskMessagePayload{}, false
	}
	if e.TaskTranscriptReaders == nil && (!e.ToolDetailsRestricted || (payload.Type != "tool_use" && payload.Type != "tool_result")) {
		return protocol.TaskMessagePayload{}, false
	}
	return payload, true
}

// sendScopedTaskMessage intersects the transcript and tool audiences with the
// existing chat and project routes. A role-scoped transcript uses member
// rooms only. The older tool-only route sends a stripped workspace copy
// after the full copy so clients that keep the first frame keep their details.
func sendScopedTaskMessage(b realtime.Broadcaster, e events.Event, payload protocol.TaskMessagePayload, audience privateProjectAudience) {
	full, err := taskMessageFrame(e, payload)
	if err != nil {
		slog.Error("failed to marshal event", "event_type", e.Type, "error", err)
		return
	}
	stripped := full
	if projection := payload.WithoutToolDetails(); projection.DetailsHidden {
		stripped, err = taskMessageFrame(e, projection)
		if err != nil {
			slog.Error("failed to marshal event", "event_type", e.Type, "error", err)
			return
		}
	}
	frameFor := func(userID string) []byte {
		toolOutput := true
		if e.TaskTranscriptReaders != nil {
			var readsTranscript bool
			toolOutput, readsTranscript = e.TaskTranscriptReaders[userID]
			if !readsTranscript {
				return nil
			}
		}
		if toolOutput && (!e.ToolDetailsRestricted || e.ToolDetailReaders[userID]) {
			return full
		}
		return stripped
	}
	toMember := func(userID string, frame []byte) {
		if frame != nil {
			b.BroadcastToScope(realtime.ScopeWorkspaceMember, realtime.WorkspaceMemberScopeID(e.WorkspaceID, userID), frame)
		}
	}

	if isChatPrivateEvent(e) {
		if e.ChatSessionOwnerID == "" || e.WorkspaceID == "" {
			slog.Warn("realtime: dropping chat event without session owner",
				"event_type", e.Type, "chat_session_id", e.ChatSessionID, "task_id", e.TaskID)
			return
		}
		if !chatOwnerMayReceive(audience, e) {
			return
		}
		realtime.M.RecordEvent(e.Type)
		toMember(e.ChatSessionOwnerID, frameFor(e.ChatSessionOwnerID))
		return
	}
	if e.MemberPrivateUserID != "" || memberPrivateEvents[e.Type] {
		if e.MemberPrivateUserID == "" || e.WorkspaceID == "" {
			slog.Warn("realtime: dropping member-private tool message without recipient",
				"event_type", e.Type, "task_id", e.TaskID)
			return
		}
		realtime.M.RecordEvent(e.Type)
		toMember(e.MemberPrivateUserID, frameFor(e.MemberPrivateUserID))
		return
	}
	if e.WorkspaceID == "" {
		return
	}
	if audience != nil {
		ctx, cancel := context.WithTimeout(context.Background(), audienceResolveTimeout)
		recipients, private, err := audience.Audience(ctx, &outboundEvent{Event: e, frame: full})
		cancel()
		if err != nil {
			logAudienceFailure(e, err)
			return
		}
		if private {
			realtime.M.RecordEvent(e.Type)
			for _, userID := range recipients {
				toMember(userID, frameFor(userID))
			}
			return
		}
	}
	realtime.M.RecordEvent(e.Type)
	if e.TaskTranscriptReaders != nil {
		for userID := range e.TaskTranscriptReaders {
			toMember(userID, frameFor(userID))
		}
		return
	}
	readers := make([]string, 0, len(e.ToolDetailReaders))
	for userID, ok := range e.ToolDetailReaders {
		if ok {
			readers = append(readers, userID)
		}
	}
	sort.Strings(readers)
	// The full frames go first: a client that keeps the first copy of a seq,
	// as clients built before details_hidden do, then keeps the full one.
	for _, userID := range readers {
		toMember(userID, full)
	}
	b.BroadcastToWorkspace(e.WorkspaceID, stripped)
}

func taskMessageFrame(e events.Event, payload protocol.TaskMessagePayload) ([]byte, error) {
	return json.Marshal(map[string]any{"type": e.Type, "payload": payload, "actor_id": e.ActorID, "actor_type": e.ActorType})
}
