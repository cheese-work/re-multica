package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/runtimepool"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ResolvePoolRuntime picks the runtime a new task for agent should target
// (RC-181). An agent with no pool rows keeps its bound runtime and reports
// pooled=false, whatever that runtime's health. An agent with any pool row is
// pooled and only ever gets a granted runtime that still exists, admits the
// agent's owner, is online, has a free slot and meets require; otherwise
// runtimepool.ErrNoEligibleRuntime means the task must hold.
//
// Stage 1 is a shadow decision: no enqueue or claim path calls this yet, so
// claims still fence on the agent's bound runtime.
func ResolvePoolRuntime(ctx context.Context, q *db.Queries, agent db.Agent, require []string, now time.Time) (runtimepool.Decision, bool, error) {
	rows, err := q.ListAgentRuntimePoolCandidates(ctx, db.ListAgentRuntimePoolCandidatesParams{AgentID: agent.ID, WorkspaceID: agent.WorkspaceID})
	if err != nil {
		return runtimepool.Decision{}, false, fmt.Errorf("list runtime pool: %w", err)
	}
	if len(rows) == 0 {
		return runtimepool.Decision{RuntimeID: agent.RuntimeID, Reason: runtimepool.ReasonHome}, false, nil
	}
	if !agent.RuntimeID.Valid {
		return runtimepool.Decision{}, true, runtimepool.ErrNoEligibleRuntime
	}
	home, err := q.GetAgentRuntime(ctx, agent.RuntimeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return runtimepool.Decision{}, true, runtimepool.ErrNoEligibleRuntime
	}
	if err != nil {
		return runtimepool.Decision{}, true, fmt.Errorf("get home runtime: %w", err)
	}
	cands := make([]runtimepool.Candidate, 0, len(rows))
	for _, r := range rows {
		// Same gates as daemon delivery: the runtime must have an owner, and a
		// private one must still admit the agent's owner.
		access := db.AgentRuntime{OwnerID: r.OwnerID, Visibility: r.Visibility.String, SharedWith: r.SharedWith}
		if !r.RuntimePresent || !access.OwnerID.Valid || (access.Visibility == "private" && !RuntimeAllowsUser(access, agent.OwnerID)) {
			continue
		}
		cands = append(cands, runtimepool.Candidate{
			RuntimeID:     r.RuntimeID,
			Provider:      r.Provider.String,
			Online:        r.Status.String == "online" && r.LastSeenAt.Valid,
			LastSeen:      r.LastSeenAt.Time,
			MaxConcurrent: int(r.MaxConcurrentTasks.Int32), // NULL reads as 0: no runtime cap
			Active:        int(r.ActiveTasks),
			Granted:       r.GrantedTags,
			Exclusive:     r.ExclusiveTags,
			// Observed stays empty until daemons report probes (stage 2), so
			// has:* requirements hold rather than trust an unverified grant.
		})
	}
	d, err := runtimepool.Select(cands, runtimepool.Request{
		Home:       agent.RuntimeID,
		Provider:   home.Provider,
		Require:    require,
		Now:        now,
		StaleAfter: time.Duration(RuntimeHeartbeatStaleSeconds * float64(time.Second)),
	})
	return d, true, err
}
