package handler

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestAgentSecretApprovalAwaitsResend(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	enablePasskeys(t)
	codec := enableAgentSecretsForTest(t, 0x31)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	session, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "agent-secret-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "secret-approval-test")
			f := newProposalFixture(t)
			mint := func() string {
				t.Helper()
				token := "mat_" + uuid.NewString()
				if _, err := testHandler.Queries.CreateTaskToken(t.Context(), db.CreateTaskTokenParams{
					TokenHash: auth.HashToken(token), TaskID: parseUUID(f.taskID), AgentID: parseUUID(f.requesterID),
					WorkspaceID: parseUUID(testWorkspaceID), UserID: parseUUID(testUserID),
					ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_, _ = testPool.Exec(context.Background(), `DELETE FROM task_token WHERE token_hash = $1`, auth.HashToken(token))
				})
				return token
			}
			taskToken := mint()
			request := func(token, id, body string) *http.Request {
				t.Helper()
				r := f.request(body)
				if id != "" {
					r = withURLParams(r, "id", testWorkspaceID, "proposalId", id)
				}
				r.Header.Set("Authorization", "Bearer "+token)
				principal := middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID, AgentID: f.requesterID, TaskID: f.taskID}
				return r.WithContext(middleware.WithPrincipal(r.Context(), principal))
			}
			const fake = "fixture-do-not-echo-me"
			const body = `{"operation":"agent.model-args.resend.v1","custom_args":["--api-key=` + fake + `"],"request_key":"secret-fixture","reason":"Rotate provider credential"}`
			badModel := testutil.Call(t, testHandler.CreateAgentConfigProposal, request(taskToken, "",
				`{"operation":"agent.model-args.update.v1","model":"gpt-5.4","reason":"Switch models"}`)).Want(http.StatusBadRequest)
			if !strings.Contains(badModel.Body.String(), "Agent Settings") {
				t.Fatal("incompatible kept override did not point to a supported action")
			}
			before := f.settings(t)
			secondToken := mint()
			created := testutil.Call(t, testHandler.CreateAgentConfigProposal, request(taskToken, "", body)).Want(http.StatusCreated).Map()
			id := created["id"].(string)
			testutil.Call(t, testHandler.CreateAgentConfigProposal, request(secondToken, "", body)).Want(http.StatusConflict)
			retry := testutil.Call(t, testHandler.CreateAgentConfigProposal, request(taskToken, "", body)).Want(http.StatusOK).Map()
			if retry["id"] != id {
				t.Fatal("proposal retry did not recover the original ID")
			}
			resend := func(token, payload string, status int) *testutil.Response {
				t.Helper()
				res := testutil.Call(t, testHandler.ResendAgentSecretApproval, request(token, id, payload)).Want(status)
				if strings.Contains(res.Body.String(), fake) {
					t.Fatal("resend disclosed the secret")
				}
				return res
			}
			resend(taskToken, body, http.StatusConflict)
			ownerCall := func(fn http.HandlerFunc, method string, data any) *testutil.Response {
				t.Helper()
				r := withURLParams(sessionRequest(owner, method, "/", data), "id", testWorkspaceID, "proposalId", id)
				r.Header.Set("Authorization", "Bearer "+session)
				r.Header.Set("X-Workspace-ID", testWorkspaceID)
				principal := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}
				r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), principal))
				return testutil.Call(t, fn, r)
			}
			var ceremony passkeyCeremony
			ownerCall(testHandler.BeginConfigApproval, http.MethodPost, nil).Want(http.StatusOK).JSON(&ceremony)
			proof := map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
			result := ownerCall(testHandler.ApplyConfigApproval, http.MethodPost, proof).Want(http.StatusAccepted)
			if result.Map()["status"] != "approved_awaiting_caller" || f.settings(t) != before || strings.Contains(result.Body.String(), fake) {
				t.Fatal("secret approval wrote agent settings or disclosed the request body")
			}
			row, err := testHandler.Queries.GetConfigApproval(t.Context(), db.GetConfigApprovalParams{ID: parseUUID(id), WorkspaceID: parseUUID(testWorkspaceID)})
			if err != nil || strings.Contains(string(row.Changes), fake) || strings.Contains(row.InputDigest, taskToken) ||
				time.Until(row.ExpiresAt.Time) > 5*time.Minute || row.AppliedAt.Valid {
				t.Fatal("secret approval did not store a short-lived, unapplied and redacted record")
			}
			ownerCall(testHandler.ApplyConfigApproval, http.MethodPost, proof).Want(http.StatusConflict)
			receipt := ownerCall(testHandler.GetConfigApprovalReceipt, http.MethodGet, nil).Want(http.StatusOK)
			if receipt.Map()["status"] != "approved_awaiting_caller" || strings.Contains(receipt.Body.String(), fake) {
				t.Fatal("awaiting receipt was not recovered with the redacted preview")
			}
			resend(secondToken, body, http.StatusConflict)
			resend(taskToken, strings.Replace(body, "Rotate", "Replace", 1), http.StatusConflict)
			if f.settings(t) != before {
				t.Fatal("a resend with the wrong credential or body changed settings")
			}
			dbfx.Exec(t, `UPDATE agent_config_proposal SET expires_at = now() - interval '1 second' WHERE id = $1`, id)
			resend(taskToken, body, http.StatusConflict)
			if got := ownerCall(testHandler.GetConfigApprovalReceipt, http.MethodGet, nil).Want(http.StatusOK).Map()["status"]; got != "expired" {
				t.Fatalf("expired receipt reported %v", got)
			}
			dbfx.Exec(t, `UPDATE agent_config_proposal SET expires_at = $2 WHERE id = $1`, id, row.ExpiresAt)
			dbfx.Exec(t, `UPDATE agent SET thinking_level = 'medium' WHERE id = $1`, f.targetID)
			resend(taskToken, body, http.StatusConflict)
			dbfx.Exec(t, `UPDATE agent SET thinking_level = 'high' WHERE id = $1`, f.targetID)
			testHandler.AgentSecrets = nil
			resend(taskToken, body, http.StatusServiceUnavailable)
			testHandler.AgentSecrets = codec
			if got := ownerCall(testHandler.GetConfigApprovalReceipt, http.MethodGet, nil).Want(http.StatusOK).Map()["status"]; got != "approved_awaiting_caller" {
				t.Fatal("approval was consumed without sealed storage")
			}
			approval := resend(taskToken, body, http.StatusOK).Map()
			target, err := testHandler.Queries.GetAgent(t.Context(), parseUUID(f.targetID))
			if err != nil {
				t.Fatal(err)
			}
			args, err := testHandler.agentCustomArgs(target)
			if err != nil || !slices.Equal(args, []string{"--api-key=" + fake}) ||
				strings.Contains(string(target.CustomArgs), fake) || len(target.CustomArgsSealed) == 0 {
				t.Fatal("sealed readback did not match the approved argument")
			}
			after := f.settings(t)
			replayed := resend(taskToken, body, http.StatusOK).Map()
			recovered := ownerCall(testHandler.GetConfigApprovalReceipt, http.MethodGet, nil).Want(http.StatusOK).Map()
			if approval["status"] != "applied" || approval["applied_at"] != replayed["applied_at"] ||
				approval["applied_at"] != recovered["applied_at"] || f.settings(t) != after ||
				replayed["continuation"].(map[string]any)["state"] != "scheduled" {
				t.Fatal("resend replay changed settings or did not recover the committed receipt and continuation")
			}
		})
	}
}
