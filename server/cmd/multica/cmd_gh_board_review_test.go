package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGHBoardReviewCurrent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pr := readyPR{}
	hasNext := false
	pr.Labels.PageInfo.HasNextPage = &hasNext
	pr.Labels.Nodes = []struct{ Name string }{{"tier-2"}, {"test"}}
	pr.TimelineItems.Nodes = []struct{ CreatedAt time.Time }{{now.Add(-time.Minute)}}
	review := boardReview{State: "success", ReviewedAt: now, Labels: []string{"test", "tier-2"}}
	if !review.current(pr) {
		t.Fatal("current board PASS was refused")
	}
	pr.TimelineItems.Nodes[0].CreatedAt = now
	if review.current(pr) {
		t.Fatal("board PASS survived return to draft")
	}
	pr.TimelineItems.Nodes = []struct{ CreatedAt time.Time }{}
	pr.Labels.Nodes[1].Name = "new-label"
	if review.current(pr) {
		t.Fatal("board PASS survived a label change")
	}
}

func TestGHBoardReviewReadyAndMerge(t *testing.T) {
	const repo = "tevo-studio/example"
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	review := boardReview{State: "success", ReviewedAt: time.Now(), Labels: []string{}}
	boardCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		boardCalls++
		q := r.URL.Query()
		if r.URL.Path != "/api/issues/MUL-1/pull-requests/board-review" ||
			q.Get("repo") != repo || q.Get("number") != "7" || q.Get("head") != head || q.Get("base") != base ||
			r.Header.Get("Authorization") != "Bearer mat_board-fixture" {
			t.Error("board request did not carry the exact pull request identity and task token")
		}
		_ = json.NewEncoder(w).Encode(review)
	}))
	defer server.Close()
	setCLITestServerEnv(t, server.URL)
	t.Setenv("MULTICA_TOKEN", "mat_board-fixture")
	env := mapEnv(map[string]string{"GH_HOST": "github.com", "MULTICA_ISSUE_IDENTIFIER": "MUL-1", "MULTICA_BOARD_REVIEW_REPO": repo})
	for _, tc := range []struct {
		name, action string
		args         []string
		wantRefusal  bool
	}{
		{"ready", "ready", []string{"7", "-R", repo}, false},
		{"merge", "merge", []string{"7", "-R", repo}, false},
		{"host-qualified", "merge", []string{"7", "-R", "github.com/" + repo}, false},
		{"repo URL", "merge", []string{"7", "-R", "https://github.com/" + repo}, false},
		{"PR URL", "merge", []string{"https://github.com/" + repo + "/pull/7"}, false},
		{"explicit no auto", "merge", []string{"7", "-R", repo, "--auto=false"}, false},
		{"auto", "merge", []string{"7", "-R", repo, "--auto"}, true},
		{"numeric true", "merge", []string{"7", "-R", repo, "--auto=1"}, true},
		{"uppercase true", "merge", []string{"7", "-R", repo, "--auto=TRUE"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action := tc.action
			args := append([]string{"pr", action}, tc.args...)
			if action == "merge" {
				args = append(args, "--match-head-commit", head)
			}
			read := func([]string) ([]byte, error) {
				response := `{"data":{"repository":{"nameWithOwner":"` + repo + `","pullRequest":{
					"number":7,"state":"OPEN","isDraft":` + strconv.FormatBool(action == "ready") + `,
					"headRefName":"agent/topic","baseRefName":"main","headRefOid":"` + head + `","baseRefOid":"` + base + `","mergeable":"MERGEABLE",
					"labels":{"pageInfo":{"hasNextPage":false},"nodes":[]},
					"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]},
					"commits":{"pageInfo":{"hasNextPage":false},"nodes":[{}]},
					"timelineItems":{"nodes":[]},"head":{"nodes":[{"commit":{
					"oid":"` + head + `","statusCheckRollup":{"state":"SUCCESS"}}}]}
				}}}}`
				return []byte(response), nil
			}
			review.State = "success"
			err := checkGHReady(args, env, read)
			if tc.wantRefusal {
				if err == nil || !strings.Contains(err.Error(), "current verdict at merge time") {
					t.Fatalf("expected auto merge to be refused, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			review.State = "failure"
			if err := checkGHReady(args, env, read); err == nil {
				t.Fatal("a superseded PASS permitted a GitHub mutation")
			}
		})
	}
	for _, selector := range []string{
		"https://github.com/" + repo + "/pull/7",
		"http://github.com/" + repo + "/pull/7",
		"https://www.github.com/" + repo + "/pull/7",
		"https://github.com/" + repo + "/pull/7/files",
	} {
		t.Run(selector, func(t *testing.T) {
			args := []string{"pr", "merge", selector, "-R", "acme/other", "--match-head-commit", head}
			if err := checkGHReady(args, env, func([]string) ([]byte, error) {
				t.Fatal("ambiguous merge must be refused before looking up the pull request")
				return nil, nil
			}); err == nil {
				t.Fatal("conflicting PR URL and repo flag permitted merge")
			}
		})
	}
	if boardCalls != 12 {
		t.Fatalf("board reads = %d, want 12", boardCalls)
	}
}
