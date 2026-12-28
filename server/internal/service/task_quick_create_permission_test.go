package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestQuickCreateInvocationPermission(t *testing.T) {
	pool := sharedTestPool(t)
	fixture := testutil.New(pool, "", "")
	tag := uuid.NewString()
	fixture.WorkspaceID = fixture.Workspace(t, "Quick create", tag)
	fixture.UserID = fixture.User(t, "Owner", "owner-"+tag+"@example.com")
	fixture.Member(t, fixture.WorkspaceID, fixture.UserID, "owner")
	member := fixture.User(t, "Member", "member-"+tag+"@example.com")
	fixture.Member(t, fixture.WorkspaceID, member, "member")
	guest := fixture.User(t, "Guest", "guest-"+tag+"@example.com")
	fixture.Member(t, fixture.WorkspaceID, guest, "guest")

	runtime := fixture.Runtime(t, "Quick create")
	privateAgent := fixture.Agent(t, "Private", runtime)
	sharedAgent := fixture.Agent(t, "Shared", runtime, testutil.Cols{"permission_mode": "public_to"})
	fixture.Insert(t, "agent_invocation_target", testutil.Cols{
		"agent_id": sharedAgent, "target_type": "workspace", "target_id": fixture.WorkspaceID,
	})

	svc := &TaskService{Queries: db.New(pool), TxStarter: pool, Bus: events.New()}
	workspaceID := util.MustParseUUID(fixture.WorkspaceID)
	unset := pgtype.UUID{}
	for _, tc := range []struct {
		name      string
		requester string
		agent     string
		allowed   bool
	}{
		{name: "private owner", requester: fixture.UserID, agent: privateAgent, allowed: true},
		{name: "private non-owner", requester: member, agent: privateAgent},
		{name: "private guest", requester: guest, agent: privateAgent},
		{name: "shared member", requester: member, agent: sharedAgent, allowed: true},
		{name: "shared guest", requester: guest, agent: sharedAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			requesterID, agentID := util.MustParseUUID(tc.requester), util.MustParseUUID(tc.agent)
			prompt := "Quick create: " + tc.name
			task, err := svc.EnqueueQuickCreateTask(ctx, workspaceID, requesterID, agentID, unset, prompt, "", "", unset, unset, nil)
			wantRows := 0
			if tc.allowed {
				if err != nil || !task.ID.Valid {
					t.Fatalf("allowed quick-create: task ID = %v, error = %v", task.ID, err)
				}
				wantRows = 1
			} else {
				if !errors.Is(err, ErrQuickCreateInvokeNotAllowed) {
					t.Errorf("quick-create error = %v, want invocation denial", err)
				}
				_, err = svc.EnqueueQuickCreateTaskWithSourceContext(ctx, workspaceID, requesterID, agentID, unset, prompt, "", "", unset, unset, nil, SourceContextCapture{})
				if !errors.Is(err, ErrQuickCreateInvokeNotAllowed) {
					t.Errorf("source-context quick-create error = %v, want invocation denial", err)
				}
			}
			if rows := fixture.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id = $1 AND context->>'prompt' = $2", agentID, prompt); rows != wantRows {
				t.Errorf("queued rows = %d, want %d", rows, wantRows)
			}
		})
	}

	t.Run("task token uses the run originator", func(t *testing.T) {
		taskID := fixture.Task(t, sharedAgent, testutil.Cols{
			"status":              "running",
			"runtime_id":          runtime,
			"originator_user_id":  fixture.UserID,
			"accountable_user_id": fixture.UserID,
			"originator_source":   "direct_human",
		})
		requesterID := util.MustParseUUID(member)
		ctx := middleware.WithPrincipal(t.Context(), middleware.Principal{
			CredentialType: middleware.CredentialTaskToken,
			TaskID:         taskID,
			AgentID:        sharedAgent,
			UserID:         member,
		})
		ctx = middleware.WithTaskRun(ctx, middleware.NewTaskRun(requesterID, util.MustParseUUID(fixture.UserID), util.MustParseUUID(fixture.UserID), requesterID))
		task, err := svc.EnqueueQuickCreateTask(ctx, workspaceID, requesterID, util.MustParseUUID(privateAgent), unset, "Delegated quick create", "", "", unset, unset, nil)
		if err != nil {
			t.Fatalf("originator owns the target agent: %v", err)
		}
		if task.OriginatorUserID != requesterID {
			t.Errorf("recorded requester = %v, want %v", task.OriginatorUserID, requesterID)
		}
	})
}
