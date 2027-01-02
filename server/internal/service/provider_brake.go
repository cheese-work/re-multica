package service

import (
	"context"
	"errors"
	"os"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type ProviderBrakePlan struct {
	Impacts    []ProviderBrakeImpact
	HoldAgents map[string][]string
}

type ProviderBrakeImpact struct {
	PrivateAutopilots int      `json:"private_autopilots"`
	AgentID           string   `json:"agent_id"`
	Name              string   `json:"name"`
	Provider          string   `json:"provider"`
	Autopilots        []string `json:"autopilots"`
}

// PlanProviderBrake uses the fallback sweep's health and approval rules
// against the proposed policy. Agents without an order are included.
func (s *TaskService) PlanProviderBrake(ctx context.Context, q *db.Queries, ws pgtype.UUID, modes map[string]string, hidden projectaccess.Hidden) (ProviderBrakePlan, error) {
	plan, err := s.planProviderBrakeRoutes(ctx, q, ws, modes, true)
	if err != nil {
		return plan, err
	}
	if len(plan.Impacts) == 0 {
		return plan, nil
	}
	autopilots, err := q.ListAutopilots(ctx, db.ListAutopilotsParams{WorkspaceID: ws,
		Status: pgtype.Text{String: "active", Valid: true}})
	if err != nil {
		return ProviderBrakePlan{}, err
	}
	byAgent := make(map[string]*ProviderBrakeImpact, len(plan.Impacts))
	for i := range plan.Impacts {
		byAgent[plan.Impacts[i].AgentID] = &plan.Impacts[i]
	}
	for _, row := range autopilots {
		ap := row.Autopilot
		agentID := ap.AssigneeID
		if ap.AssigneeType == "squad" {
			squad, err := q.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{ID: ap.AssigneeID, WorkspaceID: ws})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && squad.ArchivedAt.Valid) {
				continue
			}
			if err != nil {
				return ProviderBrakePlan{}, err
			}
			agentID = squad.LeaderID
		}
		if impact := byAgent[util.UUIDToString(agentID)]; impact != nil {
			if hidden.CanSeeProject(ap.ProjectID) {
				impact.Autopilots = append(impact.Autopilots, ap.Title)
			} else {
				impact.PrivateAutopilots++
			}
		}
	}
	for i := range plan.Impacts {
		slices.Sort(plan.Impacts[i].Autopilots)
	}
	return plan, nil
}

func (s *TaskService) planProviderBrakeRoutes(ctx context.Context, q *db.Queries, ws pgtype.UUID, modes map[string]string, holdUnrouted bool) (ProviderBrakePlan, error) {
	plan := ProviderBrakePlan{Impacts: []ProviderBrakeImpact{}, HoldAgents: map[string][]string{}}
	if len(modes) == 0 {
		return plan, nil
	}
	agents, err := q.ListAgents(ctx, ws)
	if err != nil {
		return ProviderBrakePlan{}, err
	}
	runtimes, err := q.ListAgentRuntimes(ctx, ws)
	if err != nil {
		return ProviderBrakePlan{}, err
	}
	providers := make(map[pgtype.UUID]string, len(runtimes))
	for _, rt := range runtimes {
		providers[rt.ID] = rt.Provider
	}
	rows, err := q.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
		WorkspaceID: ws, Now: pgtype.Timestamptz{Time: s.now(), Valid: true},
	})
	if err != nil {
		return ProviderBrakePlan{}, err
	}
	orders := make(map[pgtype.UUID][]fallbackEntry)
	for _, entry := range rows {
		entry.LimitMode = modes[entry.Provider]
		orders[entry.AgentID] = append(orders[entry.AgentID], entry)
	}
	for _, agent := range agents {
		provider := providers[agent.RuntimeID]
		if modes[provider] == "" {
			continue
		}
		route, err := s.providerBrakeRoute(ctx, q, orders[agent.ID], provider)
		if err != nil {
			return ProviderBrakePlan{}, err
		}
		id := util.UUIDToString(agent.ID)
		// A normal alternate takes the entire queue. When the alternate
		// is also in saver, keep priority capacity on the current saver.
		if route == "normal" || (route == "" && holdUnrouted) {
			plan.HoldAgents[provider] = append(plan.HoldAgents[provider], id)
		}
		if route != "" {
			continue
		}
		plan.Impacts = append(plan.Impacts, ProviderBrakeImpact{AgentID: id, Name: agent.Name,
			Provider: provider, Autopilots: []string{}})
	}
	return plan, nil
}

func (s *TaskService) providerBrakeRoute(ctx context.Context, q *db.Queries, entries []fallbackEntry, provider string) (string, error) {
	if len(entries) == 0 || !entries[0].Enabled || !runtimeOrderUsable(entries) {
		return "", nil
	}
	held, err := runtimeFallbackHeld(ctx, q, entries[0].AgentID)
	if err != nil || held {
		return "", err
	}
	if !slices.ContainsFunc(entries, func(e fallbackEntry) bool { return e.RuntimeID == e.CurrentRuntimeID }) {
		return "", nil
	}
	route := ""
	for _, e := range entries {
		blocked := RuntimeFallbackBlocked(e)
		if e.QuotaCapped || e.Provider == provider || (e.Provider != "claude" && e.Provider != "codex") || (blocked != "" && blocked != "provider_saver") {
			continue
		}
		if os.Getenv("MULTICA_CONFIG_WRITE_MODE") == "enforce" {
			if err := s.checkApprovedFallbackEntry(ctx, q, e); errors.Is(err, errFallbackStale) {
				continue
			} else if err != nil {
				return "", err
			}
		}
		if blocked == "" {
			return "normal", nil
		}
		route = "saver"
	}
	return route, nil
}
