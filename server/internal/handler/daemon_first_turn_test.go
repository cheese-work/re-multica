package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/daemonws"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type firstTurnClaim struct {
	ID             string          `json:"id"`
	AuthToken      string          `json:"auth_token"`
	FirstTurnIssue json.RawMessage `json:"first_turn_issue"`
}

func firstTurnClaimRequest(runtimeID string, capable bool) *http.Request {
	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
	if capable {
		req.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityCoalescedCommentsV1+","+protocol.DaemonCapabilityFirstTurnIssueV1+","+protocol.DaemonCapabilityFirstTurnIssueV2)
	}
	return withURLParam(req, "runtimeId", runtimeID)
}

// claimFirstTurn claims runtimeID's next task as a daemon that advertises
// first-turn-issue-v1 when capable is set.
func claimFirstTurn(t *testing.T, runtimeID string, capable bool) firstTurnClaim {
	t.Helper()
	req := firstTurnClaimRequest(runtimeID, capable)
	var resp struct {
		Task *firstTurnClaim `json:"task"`
	}
	w := testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK)
	w.JSON(&resp)
	if resp.Task == nil {
		t.Fatalf("expected a claimed task, got none: %s", w.Body.String())
	}
	return *resp.Task
}

// readIssueAsRun is the run's own opening read, `multica issue get <id>
// --compact --output json`, sent with the token the claim minted for it and
// the CLI's attachment URL capability.
func readIssueAsRun(t *testing.T, token, issueID string) map[string]any {
	t.Helper()
	chain := middleware.RequireWorkspaceMember(testHandler.Queries)(http.HandlerFunc(testHandler.GetIssue))
	req := testutil.WithHeaders(
		testutil.JSONRequest(http.MethodGet, "/api/issues/"+issueID+"?include=pinned_comments&compact=true", nil),
		"X-Workspace-ID", testWorkspaceID,
		"X-Client-Capabilities", ClientCapabilityStableAttachmentURLs,
		"Authorization", "Bearer "+token,
	)
	req = testutil.WithURLParams(req, "id", issueID)
	var body map[string]any
	testutil.Call(t, middleware.Auth(testHandler.Queries, nil, nil)(chain).ServeHTTP, req).Want(http.StatusOK).JSON(&body)
	return body
}

// withFirstTurnBudget overrides firstTurnIssueBudget for deterministic
// correctness tests on loaded CI runners (AGENTS.md: avoid short wall-clock
// deadlines on DB-backed correctness flows) while keeping the production
// budget intact.
func withFirstTurnBudget(t *testing.T, d time.Duration) {
	t.Helper()
	withFeatureFlag(t, testHandler, featureflags.IssueStartPack, true)
	prev := firstTurnIssueBudget
	firstTurnIssueBudget = d
	t.Cleanup(func() { firstTurnIssueBudget = prev })
}

// MUL-11514: a cold start on an issue without comments carries the issue record
// the run would read itself — the same record, through the same visibility —
// so the agent can skip its opening reads.
func TestClaimFirstTurnIssueMatchesTheRunsOwnRead(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	marker := fmt.Sprintf("ft%d", time.Now().UnixNano())
	outsider := createPlainMember(t, marker+"-outsider@multica.test")
	projectID := dbfx.Project(t, marker+" private", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
	addProjectMemberRow(t, projectID, testUserID)

	for _, tc := range []struct {
		name          string
		originator    string
		wantBlockedBy int
	}{
		// The agent's owner is in the project, and so is this originator.
		{"run for a project member", testUserID, 1},
		// A run started by someone outside the project must not learn of the
		// private blocker, although the daemon's owner could see it.
		{"run for an outsider", outsider, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := 600000 + int(time.Now().UnixNano()%100000)*10
			secret := dbfx.Issue(t, marker+" secret blocker", testutil.Cols{"project_id": projectID, "number": base})
			fileURL := "https://cdn.example.com/" + marker + "/"
			issueID := dbfx.Issue(t, marker+" assigned issue", testutil.Cols{
				"number":      base + 1,
				"description": "Fix the `login` page <b>now</b> & keep \"quotes\"\n```\nnot a fence\n```\n[spec.txt](" + fileURL + "spec.txt)",
				"metadata":    testutil.Raw(`'{"external_issue_url":"https://example.com/1"}'::jsonb`),
			})
			dbfx.InsertNoID(t, "issue_blocker", testutil.Cols{
				"workspace_id": testWorkspaceID, "issue_id": issueID, "blocker_issue_id": secret,
				"created_by_type": "member", "created_by_id": testUserID,
			}, "issue_id = $1 AND blocker_issue_id = $2", issueID, secret)
			for _, name := range []string{"spec.txt", "unreferenced.txt"} {
				dbfx.Insert(t, "attachment", testutil.Cols{
					"workspace_id": testWorkspaceID, "issue_id": issueID, "uploader_type": "member", "uploader_id": testUserID,
					"filename": name, "url": fileURL + name, "content_type": "text/plain", "size_bytes": 4,
				})
			}

			runtimeID := createClaimReclaimRuntime(t, ctx, marker+" runtime "+tc.name)
			agentID := dbfx.Agent(t, marker+" agent "+tc.name, runtimeID)
			dbfx.Task(t, agentID, testutil.Cols{
				"runtime_id": runtimeID, "issue_id": issueID,
				"originator_user_id": tc.originator, "accountable_user_id": tc.originator,
			})

			claim := claimFirstTurn(t, runtimeID, true)
			if len(claim.FirstTurnIssue) == 0 {
				t.Fatal("first_turn_issue missing for a cold start on an issue without comments")
			}
			if strings.Contains(string(claim.FirstTurnIssue), "\n") {
				t.Fatalf("first_turn_issue is not one line of JSON: %s", claim.FirstTurnIssue)
			}
			var carried map[string]any
			if err := json.Unmarshal(claim.FirstTurnIssue, &carried); err != nil {
				t.Fatalf("first_turn_issue is not JSON: %v", err)
			}
			read := readIssueAsRun(t, claim.AuthToken, issueID)
			if !reflect.DeepEqual(carried["issue"], read) {
				t.Fatalf("first_turn_issue differs from the run's own read:\n  claim %s\n  read  %v", claim.FirstTurnIssue, read)
			}
			attachments, _ := carried["issue"].(map[string]any)["attachments"].([]any)
			if len(attachments) != 1 || attachments[0].(map[string]any)["filename"] != "spec.txt" {
				t.Fatalf("attachments = %v, want only the referenced spec.txt", carried["issue"].(map[string]any)["attachments"])
			}
			blockedBy, _ := carried["issue"].(map[string]any)["blocked_by"].([]any)
			if len(blockedBy) != tc.wantBlockedBy {
				t.Fatalf("blocked_by = %v, want %d visible blocker(s)", carried["issue"].(map[string]any)["blocked_by"], tc.wantBlockedBy)
			}
			if carried["issue"].(map[string]any)["blocked_count"] != float64(1) {
				t.Fatalf("blocked_count = %v, want 1", carried["issue"].(map[string]any)["blocked_count"])
			}
			if _, ok := carried["issue"].(map[string]any)["pinned_comments"]; ok {
				t.Fatalf("compact record carries an empty pinned_comments: %s", claim.FirstTurnIssue)
			}
		})
	}
}

// Every run that does not open with the two reads, and every issue the record
// would not fully answer, gets no first-turn record: the daemon then hands the
// reads over as before.
func TestClaimFirstTurnIssueIncludesDiscussionAndContinuations(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		capable bool
		seed    func(t *testing.T, agentID, runtimeID, issueID string)
	}{
		{
			name: "daemon without the capability", capable: false,
			seed: func(t *testing.T, agentID, runtimeID, issueID string) {
				dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
			},
		},
		{
			name: "issue with a comment", capable: true,
			seed: func(t *testing.T, agentID, runtimeID, issueID string) {
				dbfx.Comment(t, issueID, "earlier discussion")
				dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
			},
		},
		{
			name: "comment-triggered run", capable: true,
			seed: func(t *testing.T, agentID, runtimeID, issueID string) {
				createCommentTriggeredClaimTask(t, ctx, agentID, runtimeID, issueID, nil)
			},
		},
		{
			name: "resumed session", capable: true,
			seed: func(t *testing.T, agentID, runtimeID, issueID string) {
				seedPriorRunWithSnapshot(t, agentID, runtimeID, issueID, "")
				dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
			},
		},
		{
			name: "record over budget", capable: true,
			seed: func(t *testing.T, agentID, runtimeID, issueID string) {
				// Each '<' is six bytes in JSON (<).
				dbfx.Exec(t, `UPDATE issue SET description = $2 WHERE id = $1`, issueID, strings.Repeat("<", maxFirstTurnIssueBytes/6+1))
				dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtimeID := createClaimReclaimRuntime(t, ctx, "First turn runtime "+tc.name)
			agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "First turn agent "+tc.name)
			tc.seed(t, agentID, runtimeID, issueID)
			if claim := claimFirstTurn(t, runtimeID, tc.capable); (len(claim.FirstTurnIssue) != 0) != (tc.name == "issue with a comment" || tc.name == "comment-triggered run" || tc.name == "resumed session") {
				t.Fatalf("first_turn_issue = %s, want none", claim.FirstTurnIssue)
			}
		})
	}
}

// With live editing on, the record carries the description flushed from the
// live session, which can be newer than the row the claim loaded. The claim's
// issue snapshot is what a later resumed run compares against, so it must
// describe that flushed description too.
func TestClaimFirstTurnIssueSnapshotsTheFlushedDescription(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFirstTurnBudget(t, 30*time.Second)
	withStartPackLive(t)
	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "First turn live runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "First turn live agent")
	dbfx.Exec(t, `UPDATE issue SET description = 'Saved' WHERE id = $1`, issueID)

	var flushCalls atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/documents/issue:"+issueID+"/flush" {
			_, _ = w.Write([]byte(`{"loaded":false}`))
			return
		}
		flushCalls.Add(1)
		// The live session stores what was typed since the last save.
		tag, err := testPool.Exec(r.Context(), `UPDATE issue SET description = 'Typed live' WHERE id = $1`, issueID)
		if err != nil {
			t.Errorf("store flushed description: %v", err)
		} else if tag.RowsAffected() != 1 {
			t.Errorf("store flushed description affected %d rows, want 1", tag.RowsAffected())
		}
		_, _ = w.Write([]byte(`{"loaded":true}`))
	}))
	defer service.Close()
	useCollab(t, service.URL)
	taskID := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})

	claim := claimFirstTurn(t, runtimeID, true)
	if got := flushCalls.Load(); got != 1 {
		t.Fatalf("collab flush calls = %d, want 1", got)
	}
	var carried struct {
		Issue struct {
			Description string `json:"description"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(claim.FirstTurnIssue, &carried); err != nil || carried.Issue.Description != "Typed live" {
		t.Fatalf("first_turn_issue must carry the flushed description, got %s (%v)", claim.FirstTurnIssue, err)
	}
	var raw []byte
	if err := testPool.QueryRow(ctx, `SELECT issue_snapshot FROM agent_task_queue WHERE id = $1`, taskID).Scan(&raw); err != nil {
		t.Fatalf("read back issue_snapshot: %v", err)
	}
	stored, ok := decodeIssueStateSnapshot(raw)
	if !ok {
		t.Fatalf("claim did not persist a decodable issue snapshot, got %q", raw)
	}
	if stored.DescriptionSHA256 != sha256Hex("Typed live") {
		t.Fatalf("issue snapshot describes the description before the flush, not the one handed to the run")
	}
}

func TestClaimNeedsFirstTurnIssueIncludesPriorWorkDirAndUnavailableResume(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/api/daemon/runtimes/r1/tasks/claim", nil)
	req.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityFirstTurnIssueV2)
	baseTask := &db.AgentTaskQueue{IssueID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}}

	if !claimNeedsFirstTurnIssue(req, baseTask, &AgentTaskResponse{}) {
		t.Fatal("expected cold-start assignment with capability to be eligible")
	}
	if !claimNeedsFirstTurnIssue(req, baseTask, &AgentTaskResponse{PriorWorkDir: "/tmp/prior-workdir"}) {
		t.Fatal("expected cross-runtime continuation to receive a pack")
	}
	if !claimNeedsFirstTurnIssue(req, baseTask, &AgentTaskResponse{PriorSessionResumeUnavailable: true}) {
		t.Fatal("expected unavailable resume to receive a pack")
	}
}

// TestClaimFirstTurnIssueFailsClosedOnFlushChangesAndErrors verifies that when
// live editing is enabled, concurrent project moves to restricted projects,
// concurrent comments arriving during flush, or collab 503 errors all omit
// first_turn_issue rather than leaking restricted content or stale descriptions.
func TestClaimFirstTurnIssueFailsClosedOnFlushChangesAndErrors(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFirstTurnBudget(t, 30*time.Second)
	withStartPackLive(t)
	ctx := context.Background()

	// Exercise preparation and final delivery independently. A cancelled
	// claim alone cannot tell us what the optional opening read contained.
	setupMove := func(t *testing.T) (runtimeID, taskID string) {
		t.Helper()
		marker := fmt.Sprintf("ftmove%d", time.Now().UnixNano())
		outsider := createPlainMember(t, marker+"-outsider@multica.test")
		restrictedProjectID := dbfx.Project(t, marker+" private", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
		addProjectMemberRow(t, restrictedProjectID, testUserID)

		runtimeID = createClaimReclaimRuntime(t, ctx, marker+" runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, marker+" agent")
		dbfx.Exec(t, `UPDATE issue SET description = 'Before move' WHERE id = $1`, issueID)

		var flushCalls atomic.Int32
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/documents/issue:"+issueID+"/flush" {
				flushCalls.Add(1)
				// Move issue into the private project and update description
				// while collab flush is in flight.
				tag, err := testPool.Exec(r.Context(), `UPDATE issue SET project_id = $1, description = 'Restricted secret' WHERE id = $2`, restrictedProjectID, issueID)
				if err != nil {
					t.Errorf("move issue during flush: %v", err)
				} else if tag.RowsAffected() != 1 {
					t.Errorf("move issue during flush affected %d rows, want 1", tag.RowsAffected())
				}
				_, _ = w.Write([]byte(`{"loaded":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"loaded":false}`))
		}))
		t.Cleanup(service.Close)
		useCollab(t, service.URL)
		t.Cleanup(func() {
			if got := flushCalls.Load(); got != 1 {
				t.Errorf("collab flush calls = %d, want 1", got)
			}
		})

		taskID = dbfx.Task(t, agentID, testutil.Cols{
			"runtime_id": runtimeID, "issue_id": issueID,
			"originator_user_id": outsider, "accountable_user_id": outsider,
		})
		return runtimeID, taskID
	}

	t.Run("opening read omits issue moved to restricted project", func(t *testing.T) {
		runtimeID, taskID := setupMove(t)
		task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(taskID))
		if err != nil {
			t.Fatal(err)
		}
		issue, err := testHandler.Queries.GetIssue(ctx, task.IssueID)
		if err != nil {
			t.Fatal(err)
		}
		record, snapshot := testHandler.firstTurnIssue(firstTurnClaimRequest(runtimeID, true), &task, issue, nil)
		if len(record) != 0 || snapshot.Description != issue.Description {
			t.Fatal("expected no opening record and the original issue description")
		}
	})

	t.Run("moved to restricted project during flush", func(t *testing.T) {
		runtimeID, taskID := setupMove(t)
		w := testutil.Call(t, testHandler.ClaimTaskByRuntime, firstTurnClaimRequest(runtimeID, true)).Want(http.StatusOK)
		if strings.TrimSpace(w.Body.String()) != `{"task":null}` {
			t.Fatal("expected an empty poll after the project move")
		}
		if dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE id = $1 AND status = 'cancelled'`, taskID) != 1 ||
			dbfx.Count(t, `SELECT count(*) FROM task_token WHERE task_id = $1`, taskID) != 0 {
			t.Fatal("expected cancellation without a task token")
		}
	})

	t.Run("comment added during flush", func(t *testing.T) {
		marker := fmt.Sprintf("ftcmt%d", time.Now().UnixNano())
		runtimeID := createClaimReclaimRuntime(t, ctx, marker+" runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, marker+" agent")

		var flushCalls atomic.Int32
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/documents/issue:"+issueID+"/flush" {
				flushCalls.Add(1)
				tag, err := testPool.Exec(r.Context(),
					`INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content) VALUES ($1, $2, 'member', $3, 'New concurrent comment')`,
					testWorkspaceID, issueID, testUserID)
				if err != nil {
					t.Errorf("insert concurrent comment during flush: %v", err)
				} else if tag.RowsAffected() != 1 {
					t.Errorf("insert concurrent comment affected %d rows, want 1", tag.RowsAffected())
				}
				_, _ = w.Write([]byte(`{"loaded":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"loaded":false}`))
		}))
		defer service.Close()
		useCollab(t, service.URL)

		dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
		claim := claimFirstTurn(t, runtimeID, true)
		if got := flushCalls.Load(); got != 1 {
			t.Fatalf("collab flush calls = %d, want 1 (test must actually exercise post-flush recheck)", got)
		}
		if !strings.Contains(string(claim.FirstTurnIssue), "New concurrent comment") {
			t.Fatalf("start pack missing comment arriving during flush: %s", claim.FirstTurnIssue)
		}
	})

	t.Run("collab flush 503 falls back to opening reads", func(t *testing.T) {
		marker := fmt.Sprintf("ft503%d", time.Now().UnixNano())
		runtimeID := createClaimReclaimRuntime(t, ctx, marker+" runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, marker+" agent")
		dbfx.Exec(t, `UPDATE issue SET description = 'Stale saved body' WHERE id = $1`, issueID)

		var flushCalls atomic.Int32
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/documents/issue:"+issueID+"/flush" {
				flushCalls.Add(1)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer service.Close()
		useCollab(t, service.URL)

		dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
		claim := claimFirstTurn(t, runtimeID, true)
		if got := flushCalls.Load(); got != 1 {
			t.Fatalf("collab flush calls = %d, want 1 (test must actually hit 503 response)", got)
		}
		if len(claim.FirstTurnIssue) != 0 {
			t.Fatalf("first_turn_issue carried stale description after collab 503: %s", claim.FirstTurnIssue)
		}
	})
}

type firstTurnCommentObserverDBTX struct {
	db.DBTX
	mu       sync.Mutex
	calls    int
	firstCtx context.Context
}

func (o *firstTurnCommentObserverDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if _, bounded := ctx.Deadline(); bounded && strings.Contains(sql, "-- name: ListPrivateProjectIDs") {
		o.mu.Lock()
		o.calls++
		if o.firstCtx == nil {
			o.firstCtx = ctx
		}
		o.mu.Unlock()
	}
	return o.DBTX.Query(ctx, sql, args...)
}

// TestClaimTasksBatchSharedFirstTurnBudgetProtectsBatchThroughput verifies that
// a slow optional first-turn path cannot starve subsequent tasks in a batch
// claim: all tasks share one bounded optional budget (production default), the
// first task's optional budget expires with context.DeadlineExceeded (whether
// in DB reads under load or in collab flush), subsequent tasks skip without
// re-opening a budget, and all 3/3 tasks deliver cleanly.
func TestClaimTasksBatchSharedFirstTurnBudgetProtectsBatchThroughput(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withStartPackLive(t)
	ctx := context.Background()
	marker := fmt.Sprintf("ftbatch%d", time.Now().UnixNano())
	daemonID := "daemon-" + marker
	providers := []string{"claude", "codex", "antigravity"}
	runtimeIDs := make([]string, 0, len(providers))
	for i, prov := range providers {
		rtID := createClaimReclaimRuntime(t, ctx, fmt.Sprintf("%s runtime %d", marker, i))
		dbfx.Exec(t, `UPDATE agent_runtime SET daemon_id = $1, provider = $2 WHERE id = $3`, daemonID, prov, rtID)
		agentID := dbfx.Agent(t, fmt.Sprintf("%s agent %d", marker, i), rtID)
		issueID := dbfx.Issue(t, fmt.Sprintf("%s issue %d", marker, i), nil)
		dbfx.Task(t, agentID, testutil.Cols{"runtime_id": rtID, "issue_id": issueID})
		runtimeIDs = append(runtimeIDs, rtID)
	}

	var collabCalls atomic.Int32
	release := make(chan struct{})
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		collabCalls.Add(1)
		// Stay blocked until after ClaimTasksByRuntime returns; returning 3/3
		// tasks while release is still open proves the client-side shared
		// first-turn budget aborted this stalled flush rather than waiting.
		select {
		case <-r.Context().Done():
		case <-release:
			_, _ = w.Write([]byte(`{"loaded":true}`))
		}
	}))
	t.Cleanup(func() {
		close(release)
		service.Close()
	})
	useCollab(t, service.URL)

	observer := &firstTurnCommentObserverDBTX{DBTX: testPool}
	h := *testHandler
	h.Queries = db.New(observer)

	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/claim", map[string]any{
		"daemon_id":   daemonID,
		"runtime_ids": runtimeIDs,
		"max_tasks":   3,
	})
	req.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityCoalescedCommentsV1+","+protocol.DaemonCapabilityFirstTurnIssueV1+","+protocol.DaemonCapabilityFirstTurnIssueV2)

	var resp struct {
		Tasks []firstTurnClaim `json:"tasks"`
	}
	testutil.Call(t, h.ClaimTasksByRuntime, req).Want(http.StatusOK).JSON(&resp)

	if len(resp.Tasks) != 3 {
		t.Fatalf("delivered %d/3 tasks; slow optional first-turn flush starved batch claim", len(resp.Tasks))
	}
	observer.mu.Lock()
	commentCalls := observer.calls
	firstBudgetCtx := observer.firstCtx
	observer.mu.Unlock()
	if commentCalls != 1 {
		t.Fatalf("first-turn ListCommentsForIssue called %d times across 3-task batch; want 1 (shared budget must expire after first attempt)", commentCalls)
	}
	if firstBudgetCtx == nil || !errors.Is(firstBudgetCtx.Err(), context.DeadlineExceeded) {
		var err error
		if firstBudgetCtx != nil {
			err = firstBudgetCtx.Err()
		}
		t.Fatalf("first-turn budget context err = %v, want context.DeadlineExceeded", err)
	}
	if got := collabCalls.Load(); got > 1 {
		t.Fatalf("collab flush called %d times across 3-task batch after shared budget expired; want <= 1", got)
	}
	for i, tk := range resp.Tasks {
		if len(tk.FirstTurnIssue) != 0 {
			t.Errorf("task[%d] unexpectedly carried first_turn_issue despite timed-out flush", i)
		}
	}
}

func TestFirstTurnIssueContextSkipsWhenHeadroomExhausted(t *testing.T) {
	t.Parallel()
	tightCtx, cancel := context.WithTimeout(context.Background(), firstTurnIssueRequestHeadroom/2)
	defer cancel()
	if ctx, c, ok := firstTurnIssueContext(tightCtx); ok {
		c()
		t.Fatalf("expected firstTurnIssueContext to skip when remaining request time < headroom, got ctx=%v", ctx)
	}
}

// TestClaimFirstTurnIssueIgnoresPriorQuickCreateSession verifies that when an
// agent runs Quick Create (which stamps issue_id onto the completed
// quick_create task row) and is then assigned the newly created zero-comment
// issue, the first execution turn does not inherit the quick_create session or
// workdir and still receives first_turn_issue.
func TestClaimFirstTurnIssueIgnoresPriorQuickCreateSession(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	marker := fmt.Sprintf("ftqc%d", time.Now().UnixNano())
	runtimeID := createClaimReclaimRuntime(t, ctx, marker+" runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, marker+" agent")

	// Seed a completed quick_create task linked to the new issue on the same
	// agent and runtime, mirroring what Quick Create leaves behind.
	dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   issueID,
		"status":     "completed",
		"session_id": "qc-session-" + marker,
		"work_dir":   "/tmp/task-qc-" + marker + "/workdir",
		"context":    testutil.Raw(`'{"type":"quick_create","prompt":"create issue"}'::jsonb`),
	})
	// Now enqueue the real first execution turn on the newly created issue.
	dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": runtimeID,
		"issue_id":   issueID,
	})

	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
	req.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityCoalescedCommentsV1+","+protocol.DaemonCapabilityFirstTurnIssueV1+","+protocol.DaemonCapabilityFirstTurnIssueV2)
	req = withURLParam(req, "runtimeId", runtimeID)
	var resp struct {
		Task *struct {
			ID             string          `json:"id"`
			PriorSessionID string          `json:"prior_session_id"`
			PriorWorkDir   string          `json:"prior_work_dir"`
			FirstTurnIssue json.RawMessage `json:"first_turn_issue"`
		} `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK).JSON(&resp)
	if resp.Task == nil {
		t.Fatal("expected claimed task")
	}
	if resp.Task.PriorSessionID != "" || resp.Task.PriorWorkDir != "" {
		t.Fatalf("first issue execution inherited quick_create session/workdir: session=%q workdir=%q", resp.Task.PriorSessionID, resp.Task.PriorWorkDir)
	}
	if len(resp.Task.FirstTurnIssue) == 0 {
		t.Fatal("first_turn_issue omitted after prior quick_create task on the same agent")
	}
}

func TestFirstTurnPackBudgetProtectsMemberAndTrigger(t *testing.T) {
	p := firstTurnPack{Issue: json.RawMessage(`{"id":"i"}`), Comments: []json.RawMessage{
		json.RawMessage(`{"content":"` + strings.Repeat("x", maxFirstTurnIssueBytes) + `"}`),
		json.RawMessage(`{"content":"owner"}`), json.RawMessage(`{"content":"trigger"}`)}, protected: []bool{false, true, true}}
	got := fitFirstTurnPackContext(context.Background(), p)
	if len(got) > maxFirstTurnIssueBytes || !strings.Contains(string(got), `"dropped_comments":1`) || !strings.Contains(string(got), "owner") || !strings.Contains(string(got), "trigger") {
		t.Fatalf("bad pack %s", got)
	}
	p.Comments = []json.RawMessage{json.RawMessage(`{"content":"` + strings.Repeat("x", maxFirstTurnIssueBytes) + `"}`)}
	p.protected = []bool{true}
	if got := fitFirstTurnPackContext(context.Background(), p); got != nil {
		t.Fatal("oversize protected content must fall back")
	}
}

func TestFirstTurnPackClaimStoredStateAndDelta(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	ctx := context.Background()
	issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(f.issueID))
	if err != nil {
		t.Fatal(err)
	}
	task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(f.taskID))
	if err != nil {
		t.Fatal(err)
	}
	old := dbfx.Comment(t, f.issueID, "old unrelated reply")
	trigger := dbfx.Comment(t, f.issueID, "trigger kept")
	child := dbfx.Comment(t, f.issueID, "trigger discussion", testutil.Cols{"parent_id": trigger})
	_ = child
	dbfx.Exec(t, `UPDATE comment SET created_at=now()-interval '3 hour',updated_at=now()-interval '3 hour' WHERE id=$1`, old)
	dbfx.Exec(t, `UPDATE agent_task_queue SET started_at=now()-interval '1 hour' WHERE id=$1`, f.authorTaskID)
	// Prior anchor belongs to this agent, independent of provider resume availability.
	dbfx.Exec(t, `UPDATE agent_task_queue SET agent_id=$2 WHERE id=$1`, f.authorTaskID, f.reviewerID)
	task.TriggerCommentID = parseUUID(trigger)
	dbfx.Insert(t, "issue_wakeup", testutil.Cols{"id": testutil.Raw("gen_random_uuid()"), "workspace_id": testWorkspaceID, "issue_id": f.issueID, "agent_id": f.reviewerID, "created_by": testUserID, "instruction": "own wakeup", "kind": "event", "mode": "once", "condition": testutil.Raw(`'{"type":"pr_checks_terminal"}'::jsonb`)})
	_, err = testHandler.Queries.UpsertAgentReviewPass(ctx, db.UpsertAgentReviewPassParams{WorkspaceID: issue.WorkspaceID, PullRequestID: parseUUID(f.prID), IssueID: issue.ID, TaskID: task.ID, ReviewerAgentID: task.AgentID, ReviewerLab: "openai", HeadSha: reviewHeadH, BaseSha: reviewBaseB, Labels: []string{"hold"}})
	if err != nil {
		t.Fatal(err)
	}
	before := f.gh.calls.Load()
	pack, err := testHandler.firstTurnPack(ctx, &task, issue, json.RawMessage(`{"id":"issue"}`), &resumedRunAnchor{StartedAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(fitFirstTurnPackContext(context.Background(), pack))
	for _, want := range []string{"trigger kept", "trigger discussion", "own wakeup", reviewHeadH, `"last_pass":"PASS"`, `"labels":["hold"]`, f.taskID, `"read_at"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("pack missing %q: %s", want, raw)
		}
	}
	if strings.Contains(raw, "old unrelated reply") {
		t.Fatal("delta includes old unrelated comment")
	}
	if f.gh.calls.Load() != before {
		t.Fatal("pack contacted GitHub")
	}
}

// RC-770 review: cold sessions cannot rely on a previous run's memory.
func TestStartPackFreshSessionIncludesOldDecisions(t *testing.T) {
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	rt := createClaimReclaimRuntime(t, ctx, "cold decision")
	a, i := createClaimReclaimAgentAndIssue(t, ctx, rt, "cold decision")
	dbfx.Task(t, a, testutil.Cols{"runtime_id": rt, "issue_id": i, "status": "completed", "started_at": testutil.Raw("now()-interval '1 hour'")})
	c := dbfx.Comment(t, i, "older decision must survive")
	dbfx.Exec(t, `UPDATE comment SET created_at=now()-interval '2 hour',updated_at=now()-interval '2 hour' WHERE id=$1`, c)
	dbfx.Task(t, a, testutil.Cols{"runtime_id": rt, "issue_id": i})
	got := claimFirstTurn(t, rt, true)
	if !strings.Contains(string(got.FirstTurnIssue), "older decision must survive") {
		t.Fatalf("cold pack lost decision: %s", got.FirstTurnIssue)
	}
}
func TestStartPackColdIncludesOtherThreadMemberReply(t *testing.T) {
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	rt := createClaimReclaimRuntime(t, ctx, "other thread")
	a, i := createClaimReclaimAgentAndIssue(t, ctx, rt, "other thread")
	root := dbfx.Comment(t, i, "other topic")
	dbfx.Comment(t, i, "owner reply outside trigger", testutil.Cols{"parent_id": root})
	createCommentTriggeredClaimTask(t, ctx, a, rt, i, nil)
	got := claimFirstTurn(t, rt, true)
	if !strings.Contains(string(got.FirstTurnIssue), "owner reply outside trigger") {
		t.Fatalf("cold pack silently lost reply: %s", got.FirstTurnIssue)
	}
}
func TestStartPackResumedCarriesOldPinnedDecision(t *testing.T) {
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	rt := createClaimReclaimRuntime(t, ctx, "pinned")
	a, i := createClaimReclaimAgentAndIssue(t, ctx, rt, "pinned")
	seedPriorRunWithSnapshot(t, a, rt, i, "")
	c := dbfx.Comment(t, i, "old pinned decision", testutil.Cols{"pinned_at": testutil.Raw("now()"), "pinned_by_type": "member", "pinned_by_id": testUserID})
	dbfx.Exec(t, `UPDATE comment SET created_at=now()-interval '2 day',updated_at=now()-interval '2 day' WHERE id=$1`, c)
	dbfx.Task(t, a, testutil.Cols{"runtime_id": rt, "issue_id": i})
	got := claimFirstTurn(t, rt, true)
	if !strings.Contains(string(got.FirstTurnIssue), "old pinned decision") {
		t.Fatalf("pack lost pinned decision: %s", got.FirstTurnIssue)
	}
}

func TestStartPackPinnedRealRPC(t *testing.T) {
	withFirstTurnBudget(t, 30*time.Second)
	ctx := context.Background()
	rt := createClaimReclaimRuntime(t, ctx, "pinned RPC")
	a, i := createClaimReclaimAgentAndIssue(t, ctx, rt, "pinned RPC")
	pin := dbfx.Comment(t, i, "RPC pinned decision", testutil.Cols{"pinned_at": testutil.Raw("now()"), "pinned_by_type": "member", "pinned_by_id": testUserID})
	dbfx.Insert(t, "attachment", testutil.Cols{"id": testutil.Raw("gen_random_uuid()"), "workspace_id": testWorkspaceID, "issue_id": i, "comment_id": pin, "uploader_type": "member", "uploader_id": testUserID, "filename": "pin-proof.txt", "url": "https://files.example.test/pin-proof.txt", "content_type": "text/plain", "size_bytes": 1})
	dbfx.Task(t, a, testutil.Cols{"runtime_id": rt, "issue_id": i})
	body, _ := json.Marshal(map[string]any{"daemon_id": "ws-daemon", "runtime_ids": []string{rt}, "max_tasks": 1})
	identity := daemonws.ClientIdentity{UserID: testUserID, WorkspaceID: testWorkspaceID, WorkspaceIDs: []string{testWorkspaceID}, RuntimeIDs: []string{rt}, Capabilities: protocol.DaemonCapabilityFirstTurnIssueV2}
	status, raw, err := testHandler.DaemonRPCHandler(ctx, identity, "tasks.claim", body)
	if err != nil || status != http.StatusOK || (!strings.Contains(string(raw), "RPC pinned decision") || !strings.Contains(string(raw), "pin-proof.txt")) {
		t.Fatalf("RPC claim: %d %s %v", status, raw, err)
	}
}
func TestFirstTurnPackLargeHistoryBudget(t *testing.T) {
	p := firstTurnPack{Issue: json.RawMessage(`{"id":"i"}`)}
	for n := 0; n < 1100; n++ {
		p.Comments = append(p.Comments, json.RawMessage(`{"content":"`+strings.Repeat("x", 2048)+`"}`))
		p.protected = append(p.protected, false)
	}
	start := time.Now()
	got := fitFirstTurnPackContext(context.Background(), p)
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("trim exceeded 250 ms: %v", elapsed)
	}
	if len(got) == 0 || len(got) > maxFirstTurnIssueBytes {
		t.Fatalf("invalid pack size: %d", len(got))
	}
}

func TestStartPackFlagOffLegacyClaims(t *testing.T) {
	withFirstTurnBudget(t, 30*time.Second)
	prev := testHandler.FeatureFlags
	testHandler.FeatureFlags = nil
	t.Cleanup(func() { testHandler.FeatureFlags = prev })
	for _, comments := range []bool{false, true} {
		t.Run(fmt.Sprint(comments), func(t *testing.T) {
			ctx := context.Background()
			rt := createClaimReclaimRuntime(t, ctx, "legacy")
			a, i := createClaimReclaimAgentAndIssue(t, ctx, rt, "legacy")
			if comments {
				dbfx.Comment(t, i, "read through CLI")
			}
			dbfx.Task(t, a, testutil.Cols{"runtime_id": rt, "issue_id": i})
			req := firstTurnClaimRequest(rt, true)
			req.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityFirstTurnIssueV1+","+protocol.DaemonCapabilityFirstTurnIssueV2)
			var resp struct {
				Task *firstTurnClaim `json:"task"`
			}
			testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK).JSON(&resp)
			if resp.Task == nil {
				t.Fatal("no claim")
			}
			if comments {
				if len(resp.Task.FirstTurnIssue) > 0 {
					t.Fatal("legacy claim with comments must omit record")
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal(resp.Task.FirstTurnIssue, &got); err != nil {
				t.Fatal(err)
			}
			want := readIssueAsRun(t, resp.Task.AuthToken, i)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("default-off payload differs from main: got %v want %v", got, want)
			}
		})
	}
}

func withStartPackLive(t *testing.T) {
	prev := testHandler.FeatureFlags
	p := featureflag.NewStaticProvider()
	p.Set(featureflags.IssueDescriptionLive, featureflag.Rule{Default: true})
	p.Set(featureflags.IssueStartPack, featureflag.Rule{Default: true})
	testHandler.FeatureFlags = featureflag.NewService(p)
	t.Cleanup(func() { testHandler.FeatureFlags = prev })
}
func TestFirstTurnPackExpiredBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := fitFirstTurnPackContext(ctx, firstTurnPack{Issue: json.RawMessage(`{"id":"i"}`)}); got != nil {
		t.Fatal("expired budget must fall back")
	}
}

type firstTurnMarshalCounter struct{ calls int }

func (c *firstTurnMarshalCounter) MarshalJSON() ([]byte, error) {
	c.calls++
	return []byte(`"control"`), nil
}
func TestFirstTurnPackMarshalsHistoryOnce(t *testing.T) {
	counter := &firstTurnMarshalCounter{}
	p := firstTurnPack{Issue: json.RawMessage(`{"id":"i"}`), PullRequests: []map[string]any{{"control": counter}}}
	for i := 0; i < 300; i++ {
		p.Comments = append(p.Comments, json.RawMessage(`{"content":"`+strings.Repeat("x", 2048)+`"}`))
		p.protected = append(p.protected, false)
	}
	if got := fitFirstTurnPackContext(context.Background(), p); len(got) == 0 {
		t.Fatal("no pack")
	}
	if counter.calls > 2 {
		t.Fatalf("metadata marshaled %d times, want at most metadata + final pack", counter.calls)
	}
}
