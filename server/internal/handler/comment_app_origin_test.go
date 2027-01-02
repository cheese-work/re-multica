package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCreateCommentCanonicalAppOrigin(t *testing.T) {
	const (
		public    = "https://app.example.test"
		alternate = "https://internal.example.test:8443"
		api       = "https://internal.example.test:8444"
		page      = "[Open the workspace](" + alternate + "/workspace/issues/123#comment)"
		login     = "```bash verify\nMULTICA_APP_URL=" + alternate + " ./multica login --server-url " + api + "\n```"
	)
	for _, tc := range []struct {
		name, content                   string
		card, member, disabled, refused bool
	}{
		{name: "login card replay", content: page + "\n\n" + login, card: true, refused: true},
		{name: "app assignment in fenced code", content: login, card: true, refused: true},
		{name: "comment page link", content: page, refused: true},
		{name: "api flag", content: "./multica login --server-url " + api},
		{name: "api probe on app origin", content: "curl " + alternate + "/api/config"},
		{name: "health probe on app origin", content: "curl " + alternate + "/health"},
		{name: "app assignment is not a probe", content: "MULTICA_APP_URL='" + alternate + "/health'", refused: true},
		{name: "member comment", content: page + "\n\n" + login, member: true},
		{name: "no canonical origin", content: page + "\n\n" + login, card: true, disabled: true},
		{name: "corrected card", content: strings.ReplaceAll(page+"\n\n"+login, alternate, public), card: true},
		{name: "different origin", content: "https://other.example.test/workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonical := public + "/"
			if tc.disabled {
				canonical = ""
			}
			t.Setenv("MULTICA_CANONICAL_APP_ORIGIN", canonical)
			t.Setenv("MULTICA_APP_URL", alternate)
			t.Setenv("MULTICA_DAEMON_SERVER_URL", api)
			f := newSupplementFixture(t, "claude", "running", false)
			body := map[string]any{"parent_id": f.triggerID}
			if tc.card {
				body = exportQuestionBody(f.triggerID)
			}
			body["content"] = tc.content
			path := "/api/issues/" + f.issueID + "/comments"
			req := agentRequest(http.MethodPost, path, body, f.agentID, f.taskID)
			if tc.member {
				req = newRequest(http.MethodPost, path, body)
			}
			before := dbfx.Count(t, "SELECT count(*) FROM comment WHERE issue_id=$1", f.issueID)
			resp := testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", f.issueID))
			if !tc.refused {
				resp.Want(http.StatusCreated)
				return
			}
			var failure struct{ Error string }
			resp.Want(http.StatusBadRequest).JSON(&failure)
			if !strings.Contains(failure.Error, public) {
				t.Fatalf("expected canonical replacement %s, got %q", public, failure.Error)
			}
			if got := dbfx.Count(t, "SELECT count(*) FROM comment WHERE issue_id=$1", f.issueID); got != before {
				t.Fatalf("refusal wrote a comment, count %d -> %d", before, got)
			}
		})
	}
}
