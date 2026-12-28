package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestManagedGitHubGrantRevokesIssuedToken(t *testing.T) {
	for _, removal := range []string{"triggerer", "agent owner", "project member", "in-flight", "no data key"} {
		t.Run(removal, func(t *testing.T) {
			if removal == "no data key" {
				t.Setenv("JWT_SECRET", "synthetic-jwt-secret-for-managed-grant-tests")
				if testHandler.AgentSecrets != nil {
					t.Fatal("expected the handler without a data-key codec")
				}
			} else {
				configureManagedRepoGrantEncryption(t)
			}
			fake := newFakeRepositoryGitHub(t, "example")
			linkGitHubInstallation(t, testWorkspaceID, "example")
			const repo = "https://github.com/example/allowed"
			setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": repo}})
			dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"agent_git_identity_mode":"bot"}'::jsonb WHERE id=$1`, testWorkspaceID)
			ownerID := dbfx.User(t, "Agent owner", "managed-grant-owner@example.invalid")
			triggerID := dbfx.User(t, "Run triggerer", "managed-grant-trigger@example.invalid")
			ownerMember := dbfx.Member(t, testWorkspaceID, ownerID, "member")
			triggerMember := dbfx.Member(t, testWorkspaceID, triggerID, "member")
			adminID := dbfx.User(t, "Workspace admin", "managed-grant-admin@example.invalid")
			guestID := dbfx.User(t, "Workspace guest", "managed-grant-guest@example.invalid")
			dbfx.Member(t, testWorkspaceID, adminID, "admin")
			dbfx.Member(t, testWorkspaceID, guestID, "guest")
			const noticeType = "managed_github_revocation_failed"
			dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE workspace_id=$1 AND type=$2", testWorkspaceID, noticeType)
			assertNotices := func(want int) {
				t.Helper()
				var owners, admins, others, unsafe int
				err := testPool.QueryRow(t.Context(), `SELECT
					count(*) FILTER (WHERE recipient_type='member' AND recipient_id=$3),
					count(*) FILTER (WHERE recipient_type='member' AND recipient_id=$4),
					count(*) FILTER (WHERE recipient_type<>'member' OR recipient_id NOT IN ($3,$4)),
					count(*) FILTER (WHERE (title || coalesce(body,'') || details::text)
						LIKE ANY (ARRAY['%' || $5::text || '%', '%' || $6::text || '%']))
					FROM inbox_item WHERE workspace_id=$1 AND type=$2`,
					testWorkspaceID, noticeType, testUserID, adminID, fakeRepositoryToken, repo).
					Scan(&owners, &admins, &others, &unsafe)
				if err != nil {
					t.Fatal(err)
				}
				if owners != want || admins != want || others != 0 || unsafe != 0 {
					t.Fatalf("revocation notices: workspace owner=%d admin=%d other=%d containing credential or repository=%d, want %d per manager",
						owners, admins, others, unsafe, want)
				}
			}
			runtimeID := dbfx.Runtime(t, "Managed grant runtime", testutil.Cols{"visibility": "public"})
			agentID := dbfx.Agent(t, "Managed grant agent", runtimeID, testutil.Cols{
				"owner_id": ownerID, "permission_mode": "public_to",
			})
			dbfx.Exec(t, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id)
				VALUES ($1,'workspace',$2)`, agentID, testWorkspaceID)
			dbfx.Cleanup(t, "DELETE FROM agent_invocation_target WHERE agent_id=$1", agentID)
			projectID := dbfx.Project(t, "Managed grant project", testutil.Cols{"visibility": "private"})
			for _, person := range []string{ownerID, triggerID} {
				dbfx.Exec(t, `INSERT INTO project_member (workspace_id,project_id,user_id) VALUES ($1,$2,$3)`, testWorkspaceID, projectID, person)
			}
			dbfx.Cleanup(t, "DELETE FROM project_member WHERE project_id=$1", projectID)
			issueID := dbfx.Issue(t, "Managed grant issue", testutil.Cols{"project_id": projectID})
			taskID := dbfx.Task(t, agentID, testutil.Cols{
				"issue_id": issueID, "runtime_id": runtimeID, "originator_user_id": triggerID, "accountable_user_id": triggerID,
			})
			claimAndStartManagedRepoTestTask(t, agentID, runtimeID, taskID)
			mint := func() *httptest.ResponseRecorder {
				r := newOwnerDaemonRequest(http.MethodPost, "/github/repo-token", daemonGitHubRepoTokenRequest{TaskID: taskID, RepoURL: repo})
				w := httptest.NewRecorder()
				testHandler.IssueDaemonGitHubRepoToken(w, withURLParam(r, "workspaceId", testWorkspaceID))
				return w
			}

			if removal == "in-flight" {
				fake.revokeStatus = http.StatusServiceUnavailable
				fake.mintStarted, fake.mintRelease = make(chan struct{}), make(chan struct{})
				reply := make(chan *httptest.ResponseRecorder, 1)
				go func() { reply <- mint() }()
				select {
				case <-fake.mintStarted:
				case w := <-reply:
					t.Fatalf("mint exited before upstream: %d %s", w.Code, w.Body)
				}
				_, err := testPool.Exec(t.Context(), "DELETE FROM member WHERE id=$1", triggerMember)
				close(fake.mintRelease)
				if err != nil {
					t.Fatal(err)
				}
				if w := <-reply; w.Code != http.StatusForbidden || bytes.Contains(w.Body.Bytes(), []byte(fakeRepositoryToken)) {
					t.Fatalf("in-flight grant was not refused: status %d", w.Code)
				}
				assertNotices(1)
				testHandler.sweepManagedGitHubGrants(t.Context())
				assertNotices(1)
				fake.mu.Lock()
				fake.revokeStatus = 0
				fake.mu.Unlock()
				dbfx.Exec(t, "UPDATE managed_github_grant SET next_attempt_at=now() WHERE task_id=$1", taskID)
				testHandler.sweepManagedGitHubGrants(t.Context())
				return
			}

			w := mint()
			var grant daemonGitHubRepoTokenResponse
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &grant) != nil || grant.Token != fakeRepositoryToken {
				t.Fatalf("mint failed, status %d: %s", w.Code, w.Body)
			}
			var sealed []byte
			var grantID pgtype.UUID
			if err := testPool.QueryRow(t.Context(), "SELECT id, sealed_token FROM managed_github_grant WHERE task_id=$1", taskID).Scan(&grantID, &sealed); err != nil {
				t.Fatal(err)
			}
			if len(sealed) == 0 || bytes.Contains(sealed, []byte(grant.Token)) {
				t.Fatal("grant was not retained as ciphertext")
			}
			if removal == "no data key" {
				wsID := parseUUID(testWorkspaceID)
				if token, err := testHandler.decryptManagedGitHubGrant(grantID, wsID, sealed); err != nil || string(token) != grant.Token {
					t.Fatal("server without a data key could not open the grant")
				}
				otherID := parseUUID(taskID)
				if _, err := testHandler.decryptManagedGitHubGrant(otherID, wsID, sealed); err == nil {
					t.Fatal("ciphertext opened under another grant ID")
				}
			}
			readCommit := func(commit string, want int) {
				fake.mu.Lock()
				fake.readCommit = commit
				fake.mu.Unlock()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, githubAPIBase+"/repos/example/allowed/commits/"+commit, nil)
				if err != nil {
					t.Fatal(err)
				}
				setGitHubAPIHeaders(req, grant.Token)
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != want {
					t.Fatalf("read commit: status %d, want %d", res.StatusCode, want)
				}
			}
			readCommit("original", http.StatusOK)
			assertNotices(0)
			switch removal {
			case "triggerer", "no data key":
				dbfx.Exec(t, "DELETE FROM member WHERE id=$1", triggerMember)
			case "agent owner":
				dbfx.Exec(t, "DELETE FROM member WHERE id=$1", ownerMember)
			case "project member":
				dbfx.Exec(t, "DELETE FROM project_member WHERE project_id=$1 AND user_id=$2", projectID, triggerID)
			}
			if w := mint(); w.Code != http.StatusForbidden {
				t.Fatalf("renewal after removal: HTTP %d", w.Code)
			}
			if removal == "no data key" {
				// A server that now has a data key must still revoke older grants.
				configureManagedRepoGrantEncryption(t)
			}
			fake.mu.Lock()
			fake.revokeStatus = http.StatusServiceUnavailable
			fake.mu.Unlock()
			var alerts bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&alerts, nil)))
			testHandler.sweepManagedGitHubGrants(t.Context())
			slog.SetDefault(logger)
			if !bytes.Contains(alerts.Bytes(), []byte("managed GitHub credential revocation failed")) ||
				bytes.Contains(alerts.Bytes(), []byte(grant.Token)) {
				t.Fatal("revocation failure alert must omit the credential")
			}
			assertNotices(1)
			var pending, waiting bool
			if err := testPool.QueryRow(t.Context(), `SELECT pending_revoke, next_attempt_at > now()
				FROM managed_github_grant WHERE task_id=$1`, taskID).Scan(&pending, &waiting); err != nil || !pending || !waiting {
				t.Fatalf("failed revocation was not queued for retry: %v", err)
			}
			dbfx.Exec(t, "UPDATE managed_github_grant SET next_attempt_at=now() WHERE task_id=$1", taskID)
			testHandler.sweepManagedGitHubGrants(t.Context())
			assertNotices(1)
			fake.mu.Lock()
			fake.revokeStatus = 0
			fake.mu.Unlock()
			if removal == "triggerer" {
				dbfx.Member(t, testWorkspaceID, triggerID, "member")
			}
			dbfx.Exec(t, "UPDATE managed_github_grant SET next_attempt_at=now() WHERE task_id=$1", taskID)
			testHandler.sweepManagedGitHubGrants(t.Context())
			readCommit("after-removal", http.StatusUnauthorized)
		})
	}
}

func TestManagedGitHubGrantRevokesAfterWorkspaceDeletion(t *testing.T) {
	configureManagedRepoGrantEncryption(t)
	fake := newFakeRepositoryGitHub(t, "example")
	fixture := newBulkDeleteFixture(t, "handler-tests-delete-managed-github-grant")
	var grantID pgtype.UUID
	if err := testPool.QueryRow(t.Context(), `
INSERT INTO managed_github_grant (workspace_id, runtime_id, agent_id, task_id, principals)
SELECT $1, runtime_id, agent_id, id, ARRAY[$3::uuid]
FROM agent_task_queue WHERE agent_id = $2 LIMIT 1
RETURNING id`, fixture.wsID, fixture.agentID, testUserID).Scan(&grantID); err != nil {
		t.Fatalf("create grant: %v", err)
	}
	dbfx.Cleanup(t, "DELETE FROM managed_github_grant WHERE id=$1", grantID)
	if pending, err := testHandler.sealManagedGitHubGrant(t.Context(), grantID, parseUUID(fixture.wsID), repositoriesInstallationToken{
		Token: fakeRepositoryToken, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil || pending {
		t.Fatalf("seal grant: pending=%t, error=%v", pending, err)
	}
	if response := deleteWorkspaceWithDeadline(t, fixture.wsID, 15*time.Second, func() {}); response.Code != http.StatusNoContent {
		t.Fatalf("delete workspace: status %d, body %s", response.Code, response.Body)
	}
	var pending bool
	if err := testPool.QueryRow(t.Context(), "SELECT pending_revoke FROM managed_github_grant WHERE id=$1", grantID).Scan(&pending); err != nil || !pending {
		t.Fatalf("workspace deletion must retain the queued grant: pending=%t, error=%v", pending, err)
	}
	testHandler.sweepManagedGitHubGrants(t.Context())
	fake.mu.Lock()
	revoked := fake.revoked
	fake.mu.Unlock()
	if revoked != 1 || bulkDeleteCount(t, "SELECT count(*)::int FROM managed_github_grant WHERE id=$1", grantID) != 0 {
		t.Fatal("the worker must revoke and remove the retained grant")
	}
}

func TestManagedGitHubGrantReservationFencesMemberRemoval(t *testing.T) {
	configureManagedRepoGrantEncryption(t)
	userID := dbfx.User(t, "Run triggerer", "managed-grant-fence@example.invalid")
	memberID := dbfx.Member(t, testWorkspaceID, userID, "member")
	runtimeID := dbfx.Runtime(t, "Managed grant fence runtime")
	agentID := dbfx.Agent(t, "Managed grant fence agent", runtimeID)
	taskID := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID})

	removal, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer removal.Rollback(t.Context())
	if _, err := removal.Exec(t.Context(), "DELETE FROM member WHERE id=$1", memberID); err != nil {
		t.Fatal(err)
	}
	// The delete trigger has already queued earlier grants, but ordinary reads
	// still see the old membership. A reservation must conflict with the delete.
	mint, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer mint.Rollback(t.Context())
	if _, err := mint.Exec(t.Context(), "SET LOCAL lock_timeout = '250ms'"); err != nil {
		t.Fatal(err)
	}
	h := Handler{Queries: db.New(mint), AgentSecrets: testHandler.AgentSecrets}
	user := parseUUID(userID)
	wsID := parseUUID(testWorkspaceID)
	task := db.AgentTaskQueue{
		ID: parseUUID(taskID), RuntimeID: parseUUID(runtimeID), AgentID: parseUUID(agentID),
	}
	scope := managedRepoScope{people: []pgtype.UUID{user}, members: []pgtype.UUID{user}}
	_, err = h.reserveManagedGitHubGrant(t.Context(), wsID, task, scope, user)
	var lockErr *pgconn.PgError
	if !errors.As(err, &lockErr) || lockErr.Code != "55P03" {
		t.Fatalf("reservation must conflict with uncommitted member removal, got %v", err)
	}
	if err := removal.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := testHandler.reserveManagedGitHubGrant(t.Context(), wsID, task, scope, user); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("reservation after committed member removal: got %v, want no grant", err)
	}
}
