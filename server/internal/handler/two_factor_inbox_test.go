package handler

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// Discover the event constants independently of the inbox copy so adding
// a new email event immediately requires a matching inbox title.
func twoFactorNoticeEvents(t *testing.T) []service.TwoFactorEvent {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../service/email_two_factor.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var events []service.TwoFactorEvent
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if typ, ok := spec.Type.(*ast.Ident); ok && typ.Name == "TwoFactorEvent" {
			for _, value := range spec.Values {
				literal, ok := value.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					t.Fatalf("use a string literal for event %v", spec.Names)
				}
				name, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				events = append(events, service.TwoFactorEvent(name))
			}
		}
		return true
	})
	if len(events) == 0 {
		t.Fatal("no two-factor notice events found")
	}
	return events
}

func TestTwoFactorAccountSecurityInbox(t *testing.T) {
	owner, _ := newTwoFactorUser(t)
	dbfx.Cleanup(t, `DELETE FROM inbox_item WHERE recipient_id = $1`, owner)
	admin := dbfx.User(t, "Security admin", uuid.NewString()+"@example.test")
	member := dbfx.User(t, "Security member", uuid.NewString()+"@example.test")
	workspace := dbfx.Workspace(t, "First", "account-security-"+uuid.NewString())
	second := dbfx.Workspace(t, "Second", "account-security-"+uuid.NewString())
	dbfx.Exec(t, `UPDATE workspace SET created_at = now() - interval '1 day' WHERE id = $1`, workspace)
	for _, ws := range []string{workspace, second} {
		dbfx.Member(t, ws, owner, "member")
	}
	dbfx.Member(t, workspace, admin, "admin")
	dbfx.Member(t, workspace, member, "member")
	user, err := testHandler.Queries.GetUser(t.Context(), parseUUID(owner))
	if err != nil {
		t.Fatal(err)
	}
	mail := 0
	testHandler.EmailService.SetAccountEmailSender(func(service.OutboundEmail) error {
		mail++
		return errors.New("mail unavailable")
	})
	t.Cleanup(func() { testHandler.EmailService.SetAccountEmailSender(nil) })

	read := func(t *testing.T, credential, ws string) []InboxItemResponse {
		t.Helper()
		var rows []InboxItemResponse
		testutil.Call(t, inboxAccessHandler(), inboxCredentialRequest(credential, ws)).
			Want(http.StatusOK).JSON(&rows)
		return rows
	}
	session := func(userID string) string {
		t.Helper()
		signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"sub": userID, "exp": time.Now().Add(time.Hour).Unix(),
		}).SignedString(auth.JWTSecret())
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	ownersSession := session(owner)
	for i, event := range twoFactorNoticeEvents(t) {
		testHandler.notifyTwoFactor(t.Context(), user, event, 3)
		rows := read(t, ownersSession, workspace)
		if len(rows) != i+1 || mail != i+1 {
			t.Fatalf("%s: inbox = %d, mail attempts = %d, want %d each", event, len(rows), mail, i+1)
		}
		row := rows[0]
		if row.Type != "account_security" || row.Title != twoFactorInboxTitles[event] || row.Body == nil ||
			!strings.Contains(*row.Body, "UTC") || !strings.Contains(*row.Body, "sign out other devices") {
			t.Fatalf("%s: missing security notice copy: %+v", event, row)
		}
		if event == service.TwoFactorRecoveryCodeUsed && !strings.Contains(*row.Body, "Recovery codes remaining: 3") {
			t.Fatalf("wrong recovery code count: %q", *row.Body)
		}
	}
	// The previous server selects member rows even for a task authorized
	// to act for this user. Its recipient filter must exclude the stored notices.
	if n := dbfx.Count(t, `SELECT count(*) FROM inbox_item
		WHERE recipient_id = $1 AND type = 'account_security' AND recipient_type = 'member'`, owner); n != 0 {
		t.Fatalf("legacy Inbox would see %d account security rows", n)
	}
	runtime := dbfx.Runtime(t, "Owner's runtime", testutil.Cols{"workspace_id": workspace, "owner_id": owner})
	agent := dbfx.Agent(t, "Owner's agent", runtime, testutil.Cols{"workspace_id": workspace, "owner_id": owner})
	task := dbfx.Task(t, agent, testutil.Cols{
		"runtime_id": runtime, "status": "running",
		"originator_user_id": owner, "accountable_user_id": owner,
	})
	for _, tc := range []struct{ name, credential, ws string }{
		{"other workspace", ownersSession, second},
		{"admin", session(admin), workspace},
		{"member", session(member), workspace},
		{"owner’s agent", inboxTaskCredential(t, task, agent, workspace, owner), workspace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rows := read(t, tc.credential, tc.ws); len(rows) != 0 {
				t.Fatalf("private inbox rows exposed: %+v", rows)
			}
		})
	}
}
