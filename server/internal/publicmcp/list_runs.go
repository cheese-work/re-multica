package publicmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// runSummary is the whole of a run that list_runs returns. The REST rows also
// carry output, error text, prompts and paths; decoding into this struct drops
// them, and any field added there later.
type runSummary struct {
	ID            string     `json:"id"`
	AgentID       string     `json:"agent_id"`
	Status        string     `json:"status"`
	CreatedAt     string     `json:"created_at"`
	StartedAt     *string    `json:"started_at,omitempty"`
	CompletedAt   *string    `json:"completed_at,omitempty"`
	FailureReason string     `json:"failure_reason,omitempty"`
	Usage         []runUsage `json:"usage,omitempty"`
}

type runUsage struct {
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
}

// handleListRuns reads the run lists behind the issue and agent pages, which
// decide what the caller may see.
func (s *Service) handleListRuns(ctx context.Context, cc *callContext, ws workspaceSummary, args map[string]any) (any, error) {
	issue := strings.TrimSpace(stringArg(args, "issue"))
	agentID := strings.TrimSpace(stringArg(args, "agent_id"))
	if (issue == "") == (agentID == "") {
		return nil, errors.New("pass either issue or agent_id")
	}
	limit := clampInt(intArg(args, "limit", 20), 1, 50)
	cursor := strings.TrimSpace(stringArg(args, "cursor"))

	var runs []runSummary
	var next string
	if agentID != "" {
		params := url.Values{"include_usage": {"true"}, "limit": {strconv.Itoa(limit)}}
		if cursor != "" {
			params.Set("before", cursor)
		}
		header, err := s.invokeJSONHeader(ctx, cc, http.MethodGet, "/api/agents/"+url.PathEscape(agentID)+"/tasks?"+params.Encode(), ws.ID, nil, nil, &runs)
		if err != nil {
			return nil, err
		}
		next = header.Get("X-Agent-Tasks-Next-Cursor")
	} else {
		// ponytail: the issue list has no paging, so each page reads the issue's
		// whole run history; add limit/before to that endpoint if it gets slow.
		if err := s.invokeJSON(ctx, cc, http.MethodGet, "/api/issues/"+url.PathEscape(issue)+"/task-runs?view=timeline", ws.ID, nil, nil, &runs); err != nil {
			return nil, err
		}
		if cursor != "" {
			// The last run of the previous page: runs started since do not shift it.
			last := slices.IndexFunc(runs, func(r runSummary) bool { return r.ID == cursor })
			if last < 0 {
				return nil, fmt.Errorf("cursor %q is not a run of this issue; list again without cursor", cursor)
			}
			runs = runs[last+1:]
		}
		if len(runs) > limit {
			runs = runs[:limit]
			next = runs[limit-1].ID
		}
	}

	out := map[string]any{"workspace": ws.Slug, "runs": append([]runSummary{}, runs...)}
	if next != "" {
		out["next_cursor"] = next
	}
	return out, nil
}
