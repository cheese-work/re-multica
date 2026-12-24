package handler

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// open_only=true must keep answering API callers from before upstream v0.17.3:
// every open issue in one response, whatever limit, offset, status, sort or
// fields say (RC-451).
func TestListIssuesOpenOnly(t *testing.T) {
	projectID := dbfx.Project(t, "open_only")
	insert := func(status, priority string) string {
		return dbfx.Issue(t, "open_only "+status, testutil.Cols{"project_id": projectID, "status": status, "priority": priority})
	}
	var high []string
	for range 101 { // one more than a page
		high = append(high, insert("todo", "high"))
	}
	// A key that is missing from the status catalog counts as open.
	high = append(high, insert("in_progress", "high"), insert("legacy_unknown", "high"))
	open := append(slices.Clone(high), insert("backlog", "low"))
	insert("done", "high")
	insert("cancelled", "high")

	ignored := map[string]string{
		"limit": "1", "offset": "5", "status": "done", "status_categories": "done", "priorities": "none",
		"sort": "title", "direction": "desc", "fields": "id", "top_level_only": "true", "q": "nothing",
	}
	for name, tc := range map[string]struct {
		params map[string]string
		want   []string
	}{
		"alone":                {nil, open},
		"with priority":        {map[string]string{"priority": "high"}, high},
		"with ignored filters": {ignored, open},
		"with another creator": {map[string]string{"creator_id": "00000000-0000-0000-0000-000000000001"}, nil},
	} {
		body := map[string]string{"open_only": "true", "project_id": projectID}
		query := "/api/issues?open_only=true&project_id=" + projectID
		for key, value := range tc.params {
			body[key] = value
			query += "&" + key + "=" + value
		}
		for method, resp := range map[string]*testutil.Response{
			"GET":  testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, query, nil)),
			"POST": testutil.Call(t, testHandler.QueryIssues, newRequest(http.MethodPost, "/api/issues/query", body)),
		} {
			t.Run(fmt.Sprintf("%s %s", method, name), func(t *testing.T) {
				var got struct {
					Issues []IssueResponse `json:"issues"`
					Total  int             `json:"total"`
				}
				resp.Want(http.StatusOK).JSON(&got)
				ids := []string{}
				for _, issue := range got.Issues {
					ids = append(ids, issue.ID)
					if issue.Title == "" {
						t.Fatal("fields was applied")
					}
				}
				want := slices.Sorted(slices.Values(tc.want))
				slices.Sort(ids)
				if !slices.Equal(ids, want) || got.Total != len(want) {
					t.Fatalf("got %d issues, total %d; want the %d open ones", len(ids), got.Total, len(want))
				}
			})
		}
	}

	// Invalid values are still refused, and any value but true has no effect.
	testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, "/api/issues?open_only=true&assignee_id=bad", nil)).Want(http.StatusBadRequest)
	var page struct {
		Issues []IssueResponse `json:"issues"`
		Total  int             `json:"total"`
	}
	testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, "/api/issues?open_only=false&limit=1&project_id="+projectID, nil)).Want(http.StatusOK).JSON(&page)
	if len(page.Issues) != 1 || page.Total != len(open)+2 {
		t.Fatalf("open_only=false: %d issues, total %d", len(page.Issues), page.Total)
	}
}
