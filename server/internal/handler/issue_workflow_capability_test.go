package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWorkflowManagementCapabilityParity(t *testing.T) {
	for _, role := range []string{"owner", "admin", "member", "guest"} {
		for _, owned := range []bool{false, true} {
			for _, machine := range []bool{false, true} {
				user := uuid.NewString()
				owner := uuid.NewString()
				if owned {
					owner = user
				}
				member := db.Member{UserID: parseUUID(user), Role: role}
				workflow := db.IssueWorkflow{OwnerID: parseUUID(owner)}
				project := db.Project{LeadType: pgtype.Text{String: "member", Valid: true}, LeadID: parseUUID(owner)}
				r := newRequestAs(user, "PATCH", "/api/issue-workflows/example", nil)
				if machine {
					r.Header.Set("X-Actor-Source", "task_token")
				}
				want := role == "owner" || role == "admin" || (owned && !machine)
				if got := testHandler.canEditIssueWorkflow(r, member, workflow); got != want {
					t.Errorf("workflow %s/owned=%v/machine=%v: got %v want %v", role, owned, machine, got, want)
				}
				if got := testHandler.canManageProjectWorkflow(r, member, project); got != want {
					t.Errorf("project %s/lead=%v/machine=%v: got %v want %v", role, owned, machine, got, want)
				}
				project.LeadType.String = "agent"
				want = role == "owner" || role == "admin"
				if got := testHandler.canManageProjectWorkflow(r, member, project); got != want {
					t.Errorf("agent lead %s: got %v want %v", role, got, want)
				}
			}
		}
	}
}

func TestWorkflowCapabilityLiveDemotionAndRetry(t *testing.T) {
	seedTestCatalog(t)
	workflow := createTestWorkflow(t, "Live capability "+workflowTestSuffix(), "in_progress")
	admin := createTestUserAndMember(t, "admin")
	for _, step := range []struct {
		role string
		code int
	}{
		{"admin", http.StatusOK}, {"member", http.StatusForbidden}, {"admin", http.StatusOK},
	} {
		if _, err := testPool.Exec(t.Context(), "UPDATE member SET role = $1 WHERE user_id = $2 AND workspace_id = $3", step.role, parseUUID(admin), parseUUID(testWorkspaceID)); err != nil {
			t.Fatal(err)
		}
		r := workflowRequest("PATCH", "/api/issue-workflows/"+workflow.ID, map[string]any{"name": "Updated " + workflowTestSuffix()})
		r.Header.Set("X-User-ID", admin)
		testutil.Call(t, testHandler.UpdateIssueWorkflow, withURLParam(r, "id", workflow.ID)).Want(step.code)
	}
}

func TestWorkflowListCapabilityParity(t *testing.T) {
	seedTestCatalog(t)
	agentID := seededReadyAgentID(t)
	wf := createTestWorkflow(t, "List parity "+workflowTestSuffix(), "in_progress", "in_review")
	instructions := "Back to {{status:in_progress}}."
	handoff := handToAgent(agentID, instructions)
	handoff["route_by_instructions"] = true
	handoff["preset"] = "balanced"
	setWorkflowHandoff(t, wf.ID, "in_review", handoff).Want(http.StatusOK)

	for _, role := range []string{"owner", "admin", "member", "guest"} {
		t.Run(role, func(t *testing.T) {
			user := createTestUserAndMember(t, role)
			req := workflowRequest("GET", "/api/issue-workflows", nil)
			req.Header.Set("X-User-ID", user)
			var list struct {
				Workflows []IssueWorkflowResponse `json:"workflows"`
			}
			testutil.Call(t, testHandler.ListIssueWorkflows, req).Want(http.StatusOK).JSON(&list)
			for _, workflow := range list.Workflows {
				if workflow.ID != wf.ID {
					continue
				}
				for _, step := range workflow.Steps {
					if step.StatusKey != "in_review" {
						continue
					}
					if role == "guest" {
						if step.Instructions != "" || step.Handler.Type != "none" || step.Handler.ID != "" || step.RouteByInstructions != nil || step.Preset != nil {
							t.Fatalf("guest should see only the step summary, got %+v", step)
						}
					} else if step.Instructions != instructions || step.Handler.Type != "agent" || step.Handler.ID != agentID ||
						step.RouteByInstructions == nil || !*step.RouteByInstructions || step.Preset == nil || *step.Preset != "balanced" {
						t.Fatalf("%s should see the full handoff, got %+v", role, step)
					}
					return
				}
			}
			t.Fatal("workflow step missing from the list")
		})
	}
}

func TestWorkflowSetupProjectionOnDetailAndWrite(t *testing.T) {
	seedTestCatalog(t)
	wf := createTestWorkflow(t, "Setup projection "+workflowTestSuffix(), "in_progress", "in_review")
	workflowOwner := createTestUserAndMember(t, "member")
	dbfx.Exec(t, "UPDATE issue_workflow SET owner_id = $1 WHERE id = $2", workflowOwner, wf.ID)
	agentID := seededReadyAgentID(t)
	const instructions = "Review the draft before moving it."
	handoff := handToAgent(agentID, instructions)
	handoff["route_by_instructions"] = true
	handoff["preset"] = "balanced"
	setWorkflowHandoff(t, wf.ID, "in_review", handoff).Want(http.StatusOK)

	path := "/api/issue-workflows/" + wf.ID
	request := func(method string, body any, restricted bool) *http.Request {
		req := withURLParam(workflowRequest(method, path, body), "id", wf.ID)
		if restricted {
			req.Header.Set("X-User-ID", workflowOwner)
			req = withoutWorkflowRead(t, req)
		}
		return req
	}
	reviewStep := func(resp IssueWorkflowResponse) IssueWorkflowStepPayload {
		t.Helper()
		if resp.ID != wf.ID || resp.Name != wf.Name {
			t.Fatal("response should retain workflow metadata")
		}
		for _, step := range resp.Steps {
			if step.StatusKey == "in_review" {
				return step
			}
		}
		t.Fatal("response should retain the board step")
		return IssueWorkflowStepPayload{}
	}

	var read, written, owner IssueWorkflowResponse
	testutil.Call(t, testHandler.GetIssueWorkflow, request(http.MethodGet, nil, true)).Want(http.StatusOK).JSON(&read)
	// The editor resends the projected steps when it saves a board edit.
	var steps []IssueWorkflowStepPayload
	for _, step := range read.Steps {
		if step.StatusKey != "blocked" {
			steps = append(steps, step)
		}
	}
	testutil.Call(t, testHandler.UpdateIssueWorkflow, request(http.MethodPatch, map[string]any{
		"description": "Updated description", "steps": steps,
	}, true)).Want(http.StatusOK).JSON(&written)
	for _, resp := range []IssueWorkflowResponse{read, written} {
		step := reviewStep(resp)
		if step.Instructions != "" || step.Handler.Type != "none" || step.Handler.ID != "" ||
			step.RouteByInstructions != nil || step.Preset != nil {
			t.Fatal("response should redact the workflow handoff setup")
		}
	}
	// The caller can remove a plain column, but removing the review column
	// or saving a dedicated handoff would discard setup they cannot read.
	testutil.Call(t, testHandler.UpdateIssueWorkflow, request(http.MethodPatch, map[string]any{
		"steps": statusSteps("in_progress"),
	}, true)).Want(http.StatusForbidden)
	handoffPath := path + "/handoffs/in_review"
	clear := map[string]any{"handler": map[string]any{"type": "none"}}
	clearReq := withURLParams(workflowRequest(http.MethodPut, handoffPath, clear), "id", wf.ID, "status", "in_review")
	clearReq.Header.Set("X-User-ID", workflowOwner)
	testutil.Call(t, testHandler.SetIssueWorkflowHandoff, withoutWorkflowRead(t, clearReq)).Want(http.StatusForbidden)

	testutil.Call(t, testHandler.GetIssueWorkflow, request(http.MethodGet, nil, false)).Want(http.StatusOK).JSON(&owner)
	step := reviewStep(owner)
	if owner.Description != "Updated description" || step.Instructions != instructions ||
		step.Handler.Type != "agent" || step.Handler.ID != agentID ||
		step.RouteByInstructions == nil || !*step.RouteByInstructions || step.Preset == nil || *step.Preset != "balanced" {
		t.Fatal("authorized read should retain the updated description and handoff setup")
	}
	for _, step := range owner.Steps {
		if step.StatusKey == "blocked" {
			t.Fatal("the board edit should remove the plain column")
		}
	}

	setWorkflowHandoff(t, wf.ID, "in_review", clear).Want(http.StatusOK).JSON(&owner)
	if step := reviewStep(owner); step.Instructions != "" || step.Handler.Type != "none" {
		t.Fatal("an authorized edit should still be able to clear setup")
	}
}

func withoutWorkflowRead(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	r = withMemberEvalCtx(t, r, requestUserID(r))
	member, _ := ctxMember(r.Context())
	member.Role = "test-no-workflow-read"
	return r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, member))
}

func TestWorkflowBriefPreviewsRespectReadCapability(t *testing.T) {
	seedTestCatalog(t)
	const instructions = "Review the draft before moving it."
	agentID := seededReadyAgentID(t)
	wf := createTestWorkflow(t, "Brief projection "+workflowTestSuffix(), "in_progress", "in_review")
	setWorkflowHandoff(t, wf.ID, "in_review", handToAgent(agentID, instructions)).Want(http.StatusOK)
	projectID := createWorkflowTestProject(t, "Brief projection")
	setProjectWorkflow(t, projectID, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	issueID := dbfx.Issue(t, "Preview issue", testutil.Cols{"project_id": projectID, "status": "todo"})

	t.Run("workflow editor", func(t *testing.T) {
		const draft = "Review this draft."
		request := func() *http.Request {
			return withURLParam(workflowRequest(http.MethodPost, "/api/issue-workflows/"+wf.ID+"/brief", map[string]any{
				"status_key": "in_review", "handler": map[string]any{"type": "agent", "id": agentID}, "instructions": draft,
			}), "id", wf.ID)
		}
		var preview struct{ Brief string }
		testutil.Call(t, testHandler.PreviewIssueWorkflowBrief, request()).Want(http.StatusOK).JSON(&preview)
		if !strings.Contains(preview.Brief, draft) {
			t.Fatal("authorized preview should show the draft instructions")
		}
		testutil.Call(t, testHandler.PreviewIssueWorkflowBrief, withoutWorkflowRead(t, request())).Want(http.StatusForbidden)
	})

	t.Run("issue move confirmation", func(t *testing.T) {
		request := func() *http.Request {
			return withURLParam(newRequest(http.MethodGet, "/api/issues/"+issueID+"/workflow-handoff?status=in_review", nil), "id", issueID)
		}
		var authorized, restricted WorkflowHandoffPreviewResponse
		testutil.Call(t, testHandler.PreviewWorkflowHandoff, request()).Want(http.StatusOK).JSON(&authorized)
		if !strings.Contains(authorized.Brief, instructions) {
			t.Fatal("authorized preview should show the saved instructions")
		}
		testutil.Call(t, testHandler.PreviewWorkflowHandoff, withoutWorkflowRead(t, request())).Want(http.StatusOK).JSON(&restricted)
		if restricted.Brief != "" {
			t.Fatal("restricted preview should omit the handoff brief")
		}
		if !restricted.Handoff || restricted.ToStatus != "in_review" || restricted.HandlerID != agentID {
			t.Fatal("restricted preview should retain the details needed to confirm the move")
		}
	})
}

func TestRestrictedWorkflowBoardEdits(t *testing.T) {
	seedTestCatalog(t)
	agentID := seededReadyAgentID(t)
	const savedInstructions = "Review the change before moving it."
	for _, tc := range []struct {
		name                string
		instructions        string
		routeByInstructions bool
		removeBlocked       bool
		clearNext           bool
		next, back          string
		wantStatus          int
		wantCode            string
	}{
		{name: "save next and return routes", instructions: savedInstructions, next: "done", back: "todo", wantStatus: http.StatusOK},
		{name: "keep omitted routes on ordinary save", instructions: savedInstructions, wantStatus: http.StatusOK},
		{name: "clear an explicitly empty route", instructions: savedInstructions, clearNext: true, wantStatus: http.StatusOK},
		{name: "remove a column and clear its route", instructions: savedInstructions, removeBlocked: true, wantStatus: http.StatusOK},
		{name: "keep a column referenced by instructions", instructions: "Review before {{status:blocked}}.", removeBlocked: true, wantStatus: http.StatusBadRequest, wantCode: "workflow_instruction_reference"},
		{name: "keep instruction-managed routing", instructions: savedInstructions, routeByInstructions: true, next: "done", wantStatus: http.StatusForbidden, wantCode: "workflow_setup_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wf := createTestWorkflow(t, "Board edits "+workflowTestSuffix(), "in_progress", "in_review")
			workflowOwner := createTestUserAndMember(t, "member")
			dbfx.Exec(t, "UPDATE issue_workflow SET owner_id = $1 WHERE id = $2", workflowOwner, wf.ID)
			handoff := handToAgent(agentID, tc.instructions)
			handoff["preset"] = "balanced"
			if tc.routeByInstructions {
				handoff["route_by_instructions"] = true
			} else {
				handoff["next_status_key"] = "blocked"
				handoff["back_status_key"] = "in_progress"
			}
			setWorkflowHandoff(t, wf.ID, "in_review", handoff).Want(http.StatusOK)

			path := "/api/issue-workflows/" + wf.ID
			review := map[string]any{"status_key": "in_review", "handler": map[string]any{"type": "none"}}
			if tc.next != "" || tc.clearNext {
				review["next_status_key"] = tc.next
			}
			if tc.back != "" {
				review["back_status_key"] = tc.back
			}
			steps := []map[string]any{{"status_key": "in_progress"}, review}
			if !tc.removeBlocked {
				steps = append(steps, map[string]any{"status_key": "blocked"})
			}
			req := withURLParam(workflowRequest(http.MethodPatch, path, map[string]any{"steps": steps}), "id", wf.ID)
			req.Header.Set("X-User-ID", workflowOwner)
			resp := testutil.Call(t, testHandler.UpdateIssueWorkflow, withoutWorkflowRead(t, req)).Want(tc.wantStatus)
			if tc.wantCode != "" {
				var failure struct{ Code, Error string }
				resp.JSON(&failure)
				if failure.Code != tc.wantCode || !strings.Contains(failure.Error, "workflow.read") ||
					strings.Contains(failure.Error, "in_review") || strings.Contains(failure.Error, tc.instructions) {
					t.Fatalf("expected permission guidance without private setup, got %+v", failure)
				}
			}

			wantNext, wantBack := tc.next, tc.back
			keepBlocked := !tc.removeBlocked || tc.wantStatus != http.StatusOK
			if tc.routeByInstructions {
				wantNext, wantBack = "", ""
			} else {
				if wantNext == "" && !tc.clearNext && keepBlocked {
					wantNext = "blocked"
				}
				if wantBack == "" {
					wantBack = "in_progress"
				}
			}
			read := withURLParam(workflowRequest(http.MethodGet, path, nil), "id", wf.ID)
			var saved IssueWorkflowResponse
			testutil.Call(t, testHandler.GetIssueWorkflow, read).Want(http.StatusOK).JSON(&saved)
			hasBlocked, hasReview := false, false
			for _, step := range saved.Steps {
				switch step.StatusKey {
				case "blocked":
					hasBlocked = true
				case "in_review":
					hasReview = true
					if step.NextStatusKey != wantNext || step.BackStatusKey != wantBack {
						t.Fatalf("saved next/return = %q/%q, want %q/%q", step.NextStatusKey, step.BackStatusKey, wantNext, wantBack)
					}
					if step.Handler.ID != agentID || step.Instructions != tc.instructions || step.Preset == nil ||
						*step.Preset != "balanced" || (step.RouteByInstructions != nil && *step.RouteByInstructions) != tc.routeByInstructions {
						t.Fatal("board edit changed the stored handoff setup")
					}
				}
			}
			if !hasReview || hasBlocked != keepBlocked {
				t.Fatalf("unexpected board columns: review=%v blocked=%v", hasReview, hasBlocked)
			}
		})
	}
}
