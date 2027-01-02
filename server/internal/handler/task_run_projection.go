package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/multica-ai/multica/server/internal/capability"
)

type taskRunAccess struct {
	detail     bool
	transcript bool
	output     bool
}

func taskRunAccessForRole(role string) taskRunAccess {
	resource := capability.Resource{Visible: true, Listed: true}
	detail := capability.Can(role, capability.RunRead, resource)
	return taskRunAccess{
		detail:     detail,
		transcript: detail && capability.Can(role, capability.RunTranscriptRead, resource),
		output:     detail && capability.Can(role, capability.RunToolOutputRead, resource),
	}
}

func (h *Handler) taskRunAccessForRequest(r *http.Request, workspaceID string) taskRunAccess {
	member, ok := ctxMember(r.Context())
	if !ok || !member.WorkspaceID.Valid {
		var err error
		member, err = h.getWorkspaceMember(r.Context(), requestUserID(r), workspaceID)
		if err != nil {
			return taskRunAccess{}
		}
	}
	if uuidToString(member.WorkspaceID) != workspaceID || uuidToString(member.UserID) != requestUserID(r) {
		return taskRunAccess{}
	}
	return taskRunAccessForRole(member.Role)
}

// taskTranscriptReaders projects the member roles read with the batch target.
// A nil audience keeps the workspace broadcast when every connected reader
// can read the full frame. An empty map still scopes the batch.
func taskTranscriptReaders(rawRoles []byte) map[string]bool {
	readers := map[string]bool{}
	var roles map[string]string
	if len(rawRoles) == 0 {
		return readers
	}
	if err := json.Unmarshal(rawRoles, &roles); err != nil {
		slog.Warn("decode task transcript member roles", "error", err)
		return readers
	}
	needsProjection := false
	for userID, role := range roles {
		if !capability.Can(role, capability.RealtimeConnect, capability.Resource{Visible: true}) {
			continue
		}
		access := taskRunAccessForRole(role)
		needsProjection = needsProjection || !access.transcript || !access.output
		if access.transcript {
			readers[userID] = access.output
		}
	}
	if len(readers) > 0 && !needsProjection {
		return nil
	}
	return readers
}

func (a taskRunAccess) projectRuns(runs []AgentTaskResponse) {
	for i := range runs {
		a.projectRun(&runs[i])
	}
}

func (a taskRunAccess) projectRun(run *AgentTaskResponse) {
	if !a.detail {
		run.ProviderWaitReason = ""
		run.QueueWait = nil
		run.TriggerSummary = nil
		run.HandoffNote = ""
		run.WakeupJoined = ""
	}
	if !a.output {
		run.Result = nil
		run.Error = nil
		run.FailureReason = ""
	}
}
