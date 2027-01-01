package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"errors"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"strings"
	"time"
)

// Full replacement, so a single {"enabled":false} clears both policies.
func validateProviderLimits(raw json.RawMessage) error {
	type limit struct {
		Mode   string    `json:"mode"`
		Until  time.Time `json:"until"`
		Reason string    `json:"reason"`
	}
	var cfg map[string]json.RawMessage
	if json.Unmarshal(raw, &cfg) != nil || (string(cfg["enabled"]) != "true" && string(cfg["enabled"]) != "false") {
		return errors.New("provider_limits requires a boolean enabled")
	}
	delete(cfg, "enabled")
	for provider, data := range cfg {
		var l limit
		var fields map[string]json.RawMessage
		if (provider != "claude" && provider != "codex") || json.Unmarshal(data, &fields) != nil || len(fields) != 3 || fields["mode"] == nil || fields["until"] == nil || fields["reason"] == nil || json.Unmarshal(data, &l) != nil {
			return errors.New("expected claude or codex with mode, until and reason")
		}
		if (l.Mode != "normal" && l.Mode != "saver" && l.Mode != "stop") || !l.Until.After(time.Now()) || strings.TrimSpace(l.Reason) == "" || len([]rune(l.Reason)) > 500 || configProposalHasCredential(l.Reason) {
			return errors.New("each provider needs normal, saver or stop, a future until and a credential-free reason up to 500 characters")
		}
	}
	return nil
}

func (h *Handler) planProviderBrake(ctx context.Context, q *db.Queries, member db.Member, raw json.RawMessage) (service.ProviderBrakePlan, error) {
	if len(raw) == 0 {
		return service.ProviderBrakePlan{Impacts: []service.ProviderBrakeImpact{}}, nil
	}
	var cfg struct {
		Enabled bool                `json:"enabled"`
		Claude  providerBrakePolicy `json:"claude"`
		Codex   providerBrakePolicy `json:"codex"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return service.ProviderBrakePlan{}, err
	}
	modes := map[string]string{}
	if cfg.Enabled {
		for provider, p := range map[string]providerBrakePolicy{"claude": cfg.Claude, "codex": cfg.Codex} {
			if p.Until.After(time.Now()) && (p.Mode == "stop" || p.Mode == "saver") {
				modes[provider] = p.Mode
			}
		}
	}
	if len(modes) == 0 {
		return service.ProviderBrakePlan{Impacts: []service.ProviderBrakeImpact{}}, nil
	}
	hidden, err := projectaccess.ForMember(ctx, q, member)
	if err != nil {
		return service.ProviderBrakePlan{}, err
	}
	return h.TaskService.PlanProviderBrake(ctx, q, member.WorkspaceID, modes, hidden)
}

type providerBrakePolicy struct {
	Mode  string    `json:"mode"`
	Until time.Time `json:"until"`
}

// Acknowledgements are supplied by the applying owner, never by the proposal.
func confirmProviderBrake(w http.ResponseWriter, impacts []service.ProviderBrakeImpact, confirmed []string) bool {
	if len(confirmed) == len(impacts) {
		if !slices.ContainsFunc(impacts, func(i service.ProviderBrakeImpact) bool {
			return !slices.Contains(confirmed, i.Provider+"/"+i.AgentID)
		}) {
			return true
		}
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":                  "Confirm each agent that has no alternate provider route.",
		"code":                   "provider_brake_confirmation_required",
		"provider_brake_impacts": impacts,
	})
	return false
}

func providerBrakeOnly(raw json.RawMessage) bool {
	var change workspaceConfigChange
	return json.Unmarshal(raw, &change) == nil && len(change.After.Limits) != 0 &&
		len(change.After.Presets) == 0 && len(change.After.Steps) == 0 && change.After.Context == nil
}

func recordProviderBrakeHolds(settings []byte, byProvider map[string][]string) ([]byte, error) {
	var full map[string]json.RawMessage
	if err := json.Unmarshal(settings, &full); err != nil {
		return nil, err
	}
	var limits map[string]json.RawMessage
	if err := json.Unmarshal(full["provider_limits"], &limits); err != nil {
		return nil, err
	}
	for provider, ids := range byProvider {
		var policy map[string]json.RawMessage
		if err := json.Unmarshal(limits[provider], &policy); err != nil {
			return nil, err
		}
		policy["hold_agents"], _ = json.Marshal(ids)
		limits[provider], _ = json.Marshal(policy)
	}
	full["provider_limits"], _ = json.Marshal(limits)
	return json.Marshal(full)
}
