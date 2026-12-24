package handler

import (
	"net/http"
	"slices"
)

// openOnlyIssueParams are the parameters open_only=true has always combined
// with. It ignores every other one, including limit, offset, status and sort.
var openOnlyIssueParams = []string{
	"workspace_id", "workspace_slug", "blocked", "priority", "assignee_id", "assignee_ids",
	"creator_id", "created_by_user_id", "project_id", "involves_user_id", "metadata", "properties",
}

// openOnlyIssuesRequest returns r without the parameters open_only=true
// ignores. Upstream refuses open_only=true since v0.17.3; this fork still
// answers it with every open issue in one response, so existing API callers
// keep working (RC-451).
func openOnlyIssuesRequest(r *http.Request) *http.Request {
	r = r.Clone(r.Context())
	query := r.URL.Query()
	for key := range query {
		if !slices.Contains(openOnlyIssueParams, key) {
			query.Del(key)
		}
	}
	r.URL.RawQuery = query.Encode()
	return r
}
