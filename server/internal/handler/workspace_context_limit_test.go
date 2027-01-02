package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func contextLimitTestWorkspace(t *testing.T) string {
	t.Helper()
	return dbfx.Insert(t, "workspace", testutil.Cols{
		"name": "Context limit test", "slug": "context-limit-" + uuid.NewString(),
	})
}

func updateContextForTest(ctx context.Context, id string, body map[string]any) *httptest.ResponseRecorder {
	req := newRequest("PATCH", "/api/workspaces/"+id, body)
	w := httptest.NewRecorder()
	testHandler.UpdateWorkspace(w, withURLParam(req.WithContext(ctx), "id", id))
	return w
}

func requireContextLimitRefusal(t *testing.T, w *httptest.ResponseRecorder, current, remove string) {
	t.Helper()
	body := w.Body.String()
	if w.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, `"code":"workspace_context_limit"`) ||
		!strings.Contains(body, "limit is 5500 characters") ||
		!strings.Contains(body, "Current length is "+current+".") ||
		!strings.Contains(body, "at least "+remove+" to save.") {
		t.Fatalf("expected context limit refusal (current %s, remove %s), got %d %s", current, remove, w.Code, body)
	}
}

func seedLegacyWorkspaceContext(t *testing.T, id, value string) {
	t.Helper()
	ctx := t.Context()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	// Seed only the test fixture as if the value predated the migration.
	if _, err := tx.Exec(ctx, "SET LOCAL session_replication_role = replica"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "UPDATE workspace SET context=$2 WHERE id=$1", id, value); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceContextLimitBoundary(t *testing.T) {
	id := contextLimitTestWorkspace(t)
	// Vietnamese text and emoji take multiple bytes and each occupies one code point.
	limit := strings.Repeat("ế🙂", 2750)
	w := updateContextForTest(t.Context(), id, map[string]any{"context": limit})
	if w.Code != http.StatusOK {
		t.Fatalf("5500 characters: got HTTP %d: %s", w.Code, w.Body.String())
	}
	w = updateContextForTest(t.Context(), id, map[string]any{"context": limit + "ế"})
	requireContextLimitRefusal(t, w, "5500", "1")
}

func TestWorkspaceContextLimitLegacy(t *testing.T) {
	id := contextLimitTestWorkspace(t)
	legacy := strings.Repeat("ế", 7324)
	seedLegacyWorkspaceContext(t, id, legacy)

	for _, tc := range []struct {
		name, value, remove string
	}{
		{"same length different text", strings.Repeat("🙂", 7324), "1"},
		{"longer", legacy + "a", "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := updateContextForTest(t.Context(), id, map[string]any{"context": tc.value, "description": "Rejected"})
			requireContextLimitRefusal(t, w, "7324", tc.remove)
		})
	}
	var description *string
	dbfx.QueryRow(t, "SELECT description FROM workspace WHERE id=$1", id).Scan(&description)
	if description != nil {
		t.Fatalf("a rejected context update applied a description: %q", *description)
	}

	w := updateContextForTest(t.Context(), id, map[string]any{"context": legacy, "description": "Saved with unchanged context"})
	if w.Code != http.StatusOK {
		t.Fatalf("unchanged legacy context: %d %s", w.Code, w.Body.String())
	}
	shorter := strings.Repeat("🙂", 7000)
	w = updateContextForTest(t.Context(), id, map[string]any{"context": shorter})
	if w.Code != http.StatusOK {
		t.Fatalf("shorter legacy context: %d %s", w.Code, w.Body.String())
	}
	var got, savedDescription string
	dbfx.QueryRow(t, "SELECT context, description FROM workspace WHERE id=$1", id).Scan(&got, &savedDescription)
	if got != shorter || savedDescription != "Saved with unchanged context" {
		t.Fatal("shorter context or the other setting was not saved")
	}
}

func TestWorkspaceContextLimitCreate(t *testing.T) {
	slug := "context-limit-" + uuid.NewString()
	dbfx.Cleanup(t, testutil.DeleteWorkspaceBySlug, slug)
	req := newRequest("POST", "/api/workspaces", map[string]any{
		"name": "Context limit test", "slug": slug, "context": strings.Repeat("🙂", 5501),
	})
	w := httptest.NewRecorder()
	testHandler.CreateWorkspace(w, req)
	requireContextLimitRefusal(t, w, "0", "1")
}

func TestWorkspaceContextLimitSetupCopy(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	seedLegacyWorkspaceContext(t, testWorkspaceID, strings.Repeat("🙂", 7324))
	dbfx.Cleanup(t, "UPDATE workspace SET context=NULL WHERE id=$1", testWorkspaceID)
	choice := strings.Replace(planChoice, `"selections":[]`, `"copy_context":true,"selections":[]`, 1)
	receipt, body := stageFixture(t, choice)

	w := stageSetup(t, testUserID, receipt.ID, body)
	requireContextLimitRefusal(t, w, "0", "1824")
	if count := dbfx.Count(t, "SELECT count(*) FROM workspace WHERE id=$1", receipt.TargetID); count != 0 {
		t.Fatal("refused setup copy left a target workspace")
	}
}

func TestWorkspaceContextLimitConcurrent(t *testing.T) {
	id := contextLimitTestWorkspace(t)
	seedLegacyWorkspaceContext(t, id, strings.Repeat("ế", 7324))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	first := strings.Repeat("ế", 7000)
	if _, err := tx.Exec(ctx, "UPDATE workspace SET context=$2 WHERE id=$1", id, first); err != nil {
		t.Fatal(err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- updateContextForTest(ctx, id, map[string]any{"context": strings.Repeat("🙂", 7100)})
	}()
	if !waitForWaiterBlockedBy(t, holderBackendPID(t, ctx, tx), 5*time.Second) {
		t.Fatal("second writer did not wait on the first writer's row lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-done:
		requireContextLimitRefusal(t, w, "7000", "101")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var stored string
	dbfx.QueryRow(t, "SELECT context FROM workspace WHERE id=$1", id).Scan(&stored)
	if stored != first {
		t.Fatal("second writer replaced the shorter context")
	}
}
