package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Pausing a machine keeps the run it already holds, leaves queued work queued,
// and hands that work out again after a resume.
func TestPausedRuntimeKeepsRunningWorkAndTakesNoNewWork(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID, ownerID, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	agentID := fx.Agent(t, "pause-agent", runtimeID, testutil.Cols{"owner_id": ownerID, "max_concurrent_tasks": 5})
	running := fx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": fx.Issue(t, "running"), "status": "running", "started_at": testutil.Raw("now()")})
	queued := fx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": fx.Issue(t, "queued"), "status": "queued"})
	rt := util.MustParseUUID(runtimeID)

	w := patchRuntimeCustomName(ownerID, runtimeID, map[string]any{"paused": true, "pause_reason": "  maintenance  "})
	if w.Code != http.StatusOK {
		t.Fatalf("pause: got %d: %s", w.Code, w.Body.String())
	}
	var resp AgentRuntimeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.PausedAt == nil || resp.PauseReason == nil || *resp.PauseReason != "maintenance" {
		t.Fatalf("pause response = %v %v, want a time and the trimmed reason", resp.PausedAt, resp.PauseReason)
	}

	single, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, rt)
	if err != nil || single != nil {
		t.Fatalf("paused runtime claimed %v (err %v), want nothing", single, err)
	}
	batch, _, err := testHandler.TaskService.ClaimTasksForRuntimes(ctx, []pgtype.UUID{rt}, 8)
	if err != nil || len(batch) != 0 {
		t.Fatalf("paused runtime batch-claimed %d (err %v), want 0", len(batch), err)
	}
	byAgent, err := testHandler.TaskService.ClaimTask(ctx, util.MustParseUUID(agentID))
	if err != nil || byAgent != nil {
		t.Fatalf("paused runtime agent-claimed %v (err %v), want nothing", byAgent, err)
	}
	for id, want := range map[string]string{running: "running", queued: "queued"} {
		var got string
		if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("task status = %q (err %v), want %q", got, err, want)
		}
	}

	if w := patchRuntimeCustomName(ownerID, runtimeID, map[string]any{"paused": false}); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "maintenance") {
		t.Fatalf("resume: got %d: %s", w.Code, w.Body.String())
	}
	claimed, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, rt)
	if err != nil || claimed == nil || util.UUIDToString(claimed.ID) != queued {
		t.Fatalf("after resume claimed %v (err %v), want %s", claimed, err, queued)
	}
}

// Pausing the machine covers every runtime on its daemon, but a member who is
// not an admin only pauses their own, as with a machine rename.
func TestPauseMachineScopeAndPermission(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID, ownerID, plainMemberID := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	daemonID := "pause-machine-" + runtimeID
	if _, err := testPool.Exec(ctx, `UPDATE agent_runtime SET daemon_id = $2 WHERE id = $1`, runtimeID, daemonID); err != nil {
		t.Fatal(err)
	}
	mine := fx.Runtime(t, "pause-mine", testutil.Cols{"daemon_id": daemonID, "owner_id": ownerID, "provider": "codex"})
	theirs := fx.Runtime(t, "pause-theirs", testutil.Cols{"daemon_id": daemonID, "owner_id": plainMemberID, "provider": "gemini"})

	if w := patchRuntimeCustomName(plainMemberID, runtimeID, map[string]any{"paused": true}); w.Code != http.StatusForbidden {
		t.Fatalf("plain member: got %d, want 403", w.Code)
	}
	if w := patchRuntimeCustomName(ownerID, runtimeID, map[string]any{"paused": true, "pause_reason": strings.Repeat("x", 201)}); w.Code != http.StatusBadRequest {
		t.Fatalf("long reason: got %d, want 400", w.Code)
	}
	if w := patchRuntimeCustomName(ownerID, runtimeID, map[string]any{"pause_reason": "no state"}); w.Code != http.StatusBadRequest {
		t.Fatalf("reason without paused: got %d, want 400", w.Code)
	}
	if w := patchRuntimeCustomName(ownerID, runtimeID, map[string]any{"paused": true, "apply_to_machine": true}); w.Code != http.StatusOK {
		t.Fatalf("pause machine: got %d: %s", w.Code, w.Body.String())
	}
	for id, want := range map[string]bool{runtimeID: true, mine: true, theirs: false} {
		var paused bool
		if err := testPool.QueryRow(ctx, `SELECT paused_at IS NOT NULL FROM agent_runtime WHERE id = $1`, id).Scan(&paused); err != nil || paused != want {
			t.Fatalf("runtime %s paused = %v (err %v), want %v", id, paused, err, want)
		}
	}
}

// A pause does not commit while a claim on the runtime is in flight, so once
// the PATCH returns no claim can still land on the paused runtime.
func TestPauseWaitsForInFlightClaim(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, ownerID, _ := runtimeVisibilityFixture(t)
	claimTx, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer claimTx.Rollback(context.Background())
	if err := db.New(claimTx).LockRuntimeClaimCapacity(t.Context(), util.MustParseUUID(runtimeID)); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- patchRuntimeCustomName(ownerID, runtimeID, map[string]any{"paused": true}).Code }()
	select {
	case code := <-done:
		t.Fatalf("pause returned %d while a claim held the runtime lock", code)
	case <-time.After(300 * time.Millisecond):
	}
	if err := claimTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("pause after the claim: got %d", code)
	}
}
