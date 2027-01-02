package handler

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/transitiongate"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func (e *instanceEmail) SwitchInventory(serverStates map[string]featureflags.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), requestUserID(r)
		if id == "" || !middleware.IsPrimaryLoginSession(ctx) || isMachineCredentialActor(r) || middleware.IsPersonalAccessToken(ctx) {
			writeError(w, http.StatusForbidden, "the switch inventory requires an owner signed in to Multica")
			return
		}
		workspace, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace id")
		if !ok {
			return
		}
		user := parseUUID(id)
		member, err := e.h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: user, WorkspaceID: workspace})
		if err != nil || member.Role != "owner" {
			writeError(w, http.StatusForbidden, "the switch inventory requires a workspace owner")
			return
		}

		ws, err := e.h.Queries.GetWorkspace(ctx, workspace)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not load switch inventory")
			return
		}
		runtimes, err := e.h.Queries.ListVisibleAgentRuntimes(ctx, db.ListVisibleAgentRuntimesParams{WorkspaceID: workspace, OwnerID: user})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not load machine switch reports")
			return
		}
		operator, allowed := e.owner(r)
		evalCtx := featureflag.WithEvalContext(ctx, featureflag.EvalContext{WorkspaceID: uuidToString(workspace), UserID: id})
		now := time.Now()
		read := func(item featureflags.Switch) featureflags.State {
			if item.Kind == "workspace" {
				return workspaceInventoryState(ws, item.Key)
			}
			switch item.Key {
			case "MULTICA_FLOW_RECOVERY":
				if flowRecoveryEnabled() {
					return featureflags.On
				}
				return featureflags.LogOnly
			case featureflags.AgentReviewStatus:
				return featureflags.BooleanState(featureflags.AgentReviewStatusEnabled(evalCtx, e.h.FeatureFlags))
			}
			if state, ok := serverStates[item.Key]; ok {
				return state
			}
			if strings.ToUpper(item.Key) == item.Key {
				return featureflags.Unknown
			}
			return featureflags.BooleanState(e.h.FeatureFlags.IsEnabled(evalCtx, item.Key, false))
		}
		writeJSON(w, http.StatusOK, featureflags.ProjectSwitches(featureflags.SwitchRegistry(), allowed && operator.Role == "owner", read, inventoryMachineReports(runtimes, now), now))
	}
}

func flowRecoveryEnabled() bool {
	return os.Getenv("MULTICA_FLOW_RECOVERY") == "enabled"
}

func workspaceInventoryState(ws db.Workspace, key string) featureflags.State {
	raw := ws.Settings
	switch key {
	case "runtime_fallback_enabled":
		return featureflags.BooleanState(runtimeFallbackEnabled(ws))
	case "delivery_gate":
		return featureflags.BooleanState(deliveryGateOn(ws))
	case transitiongate.SettingKey:
		return featureflags.BooleanState(transitiongate.ParseSettings(raw).Enabled)
	case util.AskGuardSettingKey:
		switch util.AskGuardMode(raw) {
		case util.AskGuardBlock:
			return featureflags.On
		case util.AskGuardWarn:
			return featureflags.LogOnly
		default:
			return featureflags.Off
		}
	default:
		var settings map[string]json.RawMessage
		return featureflags.BooleanState(json.Unmarshal(raw, &settings) == nil && string(settings[key]) == "true")
	}
}

func inventoryMachineReports(runtimes []db.AgentRuntime, now time.Time) []featureflags.MachineReport {
	type observation struct {
		online bool
		seen   time.Time
	}
	var reports []featureflags.MachineReport
	positions := make(map[string]int)
	latest := make(map[string]observation)
	cutoff := now.Add(-time.Duration(service.RuntimeHeartbeatStaleSeconds) * time.Second)
	for _, runtime := range runtimes {
		key := runtime.DaemonID.String
		if runtime.RuntimeMode != "local" || key == "" {
			continue
		}
		online := runtime.Status == "online" && runtime.LastSeenAt.Valid && !runtime.LastSeenAt.Time.Before(cutoff)
		if previous, ok := latest[key]; ok && (previous.online && !online || previous.online == online && !runtime.LastSeenAt.Time.After(previous.seen)) {
			continue
		}
		name := runtime.DeviceInfo
		if name == "" {
			name = runtime.Name
		}
		var metadata struct {
			Switches map[string]featureflags.State `json:"switches"`
		}
		_ = json.Unmarshal(runtime.Metadata, &metadata)
		report := featureflags.MachineReport{Name: name, Online: online, Switches: metadata.Switches}
		if position, ok := positions[key]; ok {
			reports[position] = report
		} else {
			positions[key] = len(reports)
			reports = append(reports, report)
		}
		latest[key] = observation{online: online, seen: runtime.LastSeenAt.Time}
	}
	return reports
}
