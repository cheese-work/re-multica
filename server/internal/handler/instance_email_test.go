package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestInstanceEmailGuards(t *testing.T) {
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	key, _ := enrollPasskey(t, owner, email)
	member, _ := newTwoFactorUser(t)
	otherAdmin, _ := newTwoFactorUser(t)
	workspace := dbfx.Workspace(t, "Operator", "operator-"+uuid.NewString())
	other := dbfx.Workspace(t, "Other", "other-"+uuid.NewString())
	dbfx.Member(t, workspace, owner, "owner")
	dbfx.Member(t, workspace, member, "member")
	dbfx.Member(t, other, otherAdmin, "admin")
	t.Setenv("SMTP_HOST", "")
	t.Setenv("RESEND_API_KEY", "")
	t.Setenv("RESEND_FROM_EMAIL", "default@example.test")
	h := Handler{DB: testHandler.DB, Queries: testHandler.Queries, TxStarter: testHandler.TxStarter, Passkeys: testHandler.Passkeys}
	h.EmailService = service.NewEmailService()
	e := h.InstanceEmail(workspace)
	request := func(id string, body any) *http.Request {
		r := sessionRequest(id, http.MethodPost, "/", body)
		signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "email-browser"}).SignedString(auth.JWTSecret())
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+signed)
		p := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: id, Client: auth.SessionClientLogin}
		return r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), p))
	}
	for _, id := range []string{member, otherAdmin} {
		var availability any
		testutil.Call(t, e.Get, request(id, nil)).Want(http.StatusOK).JSON(&availability)
		if availability != nil {
			t.Fatal("email settings disclosed to non-owner")
		}
		for _, endpoint := range []http.HandlerFunc{e.Preview, e.Test, e.Confirm} {
			testutil.Call(t, endpoint, request(id, nil)).Want(http.StatusForbidden)
		}
	}
	var availability any
	testutil.Call(t, h.InstanceEmail("").Get, request(owner, nil)).Want(http.StatusOK).JSON(&availability)
	if availability != nil {
		t.Fatal("settings available with no operator workspace")
	}
	before, err := readInstanceEmail(t.Context(), h.DB)
	if err != nil {
		t.Fatal(err)
	}
	req := emailSettingsRequest{Settings: service.EmailSettings{Address: "new@example.test"}, Version: before.Version}
	for _, invalid := range []service.EmailSettings{{Name: "bad\r\nheader"}, {Footer: "<b>bad</b>"}, {Support: "http://example.test"}, {Logo: "javascript:bad"}} {
		testutil.Call(t, e.Preview, request(owner, emailSettingsRequest{Settings: invalid})).Want(http.StatusBadRequest)
	}
	t.Cleanup(func() {
		if _, err := h.DB.Exec(context.Background(), "DELETE FROM instance_email_test WHERE actor_id=$1", owner); err != nil {
			t.Error(err)
		}
	})
	testutil.Call(t, e.Test, request(owner, req)).Want(http.StatusUnprocessableEntity)
	var ceremony passkeyCeremony
	testutil.Call(t, e.Confirm, request(owner, req)).Want(http.StatusOK).JSON(&ceremony)
	req.Proof = &SecondFactorRequest{Method: twoFactorMethodPasskey, Ceremony: ceremony.Ceremony, Credential: key.get(t, ceremony.Options)}
	testutil.Call(t, e.Confirm, request(owner, req)).Want(http.StatusUnprocessableEntity)
	after, err := readInstanceEmail(t.Context(), h.DB)
	if err != nil || before != after {
		t.Fatalf("failed test changed email settings: %v", err)
	}

	req.Settings = service.EmailSettings{Support: "help@example.test"}
	req.Proof = nil
	testutil.Call(t, e.Confirm, request(owner, req)).Want(http.StatusOK).JSON(&ceremony)
	req.Proof = &SecondFactorRequest{Method: twoFactorMethodPasskey, Ceremony: ceremony.Ceremony, Credential: key.get(t, ceremony.Options)}
	t.Cleanup(func() {
		if _, err := h.DB.Exec(context.Background(), "DELETE FROM instance_email_revision WHERE actor_id=$1", owner); err != nil {
			t.Error(err)
		}
	})
	testutil.Call(t, e.Confirm, request(owner, req)).Want(http.StatusNoContent)
	testutil.Call(t, e.Confirm, request(owner, req)).Want(http.StatusConflict)
	after, err = readInstanceEmail(t.Context(), h.DB)
	if err != nil || after.Support != req.Settings.Support {
		t.Fatalf("support override not saved: %v", err)
	}
}
