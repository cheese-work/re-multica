package handler

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestConnectedApps_ManagementCapabilityParity(t *testing.T) {
	f := newAppsFixture(t)
	ctx := context.Background()
	ws, agent := parseUUID(testWorkspaceID), parseUUID(f.agentID)
	for _, role := range []string{"owner", "admin", "member", "guest"} {
		user := createTestUserAndMember(t, role)
		for _, owned := range []bool{false, true} {
			owner := testUserID
			if owned {
				owner = user
			}
			if _, err := testPool.Exec(ctx, "UPDATE agent SET owner_id = $2 WHERE id = $1", agent, parseUUID(owner)); err != nil {
				t.Fatal(err)
			}
			want := role == "owner" || role == "admin" || (role == "member" && owned)
			if got := f.h.CanManageAgent(ctx, ws, agent, parseUUID(user)); got != want {
				t.Errorf("%s/owned=%v: got %v, want %v", role, owned, got, want)
			}
		}
		w := httptest.NewRecorder()
		_, _, admin, ok := f.h.appsMember(w, appsReqAs(t, user, "GET", "/api/apps", nil))
		if !ok || admin != (role == "owner" || role == "admin") {
			t.Errorf("appsMember %s: admin=%v ok=%v", role, admin, ok)
		}
	}
	if _, err := testPool.Exec(ctx, "UPDATE agent SET owner_id = $2 WHERE id = $1", agent, parseUUID(f.member)); err != nil {
		t.Fatal(err)
	}
	if !f.h.CanManageAgent(ctx, ws, agent, parseUUID(f.member)) {
		t.Fatal("member owner denied")
	}
	if _, err := testPool.Exec(ctx, "UPDATE member SET role = 'guest' WHERE user_id = $1 AND workspace_id = $2", parseUUID(f.member), ws); err != nil {
		t.Fatal(err)
	}
	if f.h.CanManageAgent(ctx, ws, agent, parseUUID(f.member)) {
		t.Fatal("revoked management cached")
	}
	if _, err := testPool.Exec(ctx, "UPDATE member SET role = 'member' WHERE user_id = $1 AND workspace_id = $2", parseUUID(f.member), ws); err != nil {
		t.Fatal(err)
	}
	if !f.h.CanManageAgent(ctx, ws, agent, parseUUID(f.member)) {
		t.Fatal("retry did not recover")
	}
	if f.h.CanManageAgent(ctx, parseUUID(uuid.NewString()), agent, parseUUID(f.member)) {
		t.Fatal("foreign workspace admitted")
	}
	if f.h.CanManageAgent(ctx, ws, agent, pgtype.UUID{}) {
		t.Fatal("missing human admitted")
	}
	if f.h.CanManageAgent(ctx, ws, parseUUID(uuid.NewString()), parseUUID(f.member)) {
		t.Fatal("failed agent lookup admitted")
	}
	if _, err := testPool.Exec(ctx, "UPDATE agent SET archived_at = NOW() WHERE id = $1", agent); err != nil {
		t.Fatal(err)
	}
	if f.h.CanManageAgent(ctx, ws, agent, parseUUID(f.member)) {
		t.Fatal("archived agent admitted")
	}
}
