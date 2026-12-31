package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
)

func TestOutboundReviewRequiresOwnerLogin(t *testing.T) {
	owner, _ := newTwoFactorUser(t)
	admin, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	dbfx.Member(t, testWorkspaceID, admin, "admin")
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "review-browser"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, tc := range []struct {
			id         string
			credential middleware.CredentialType
			expected   int
		}{
			{owner, middleware.CredentialTaskToken, http.StatusForbidden},
			{owner, middleware.CredentialPAT, http.StatusForbidden},
			{admin, middleware.CredentialSessionBearer, http.StatusForbidden},
			{owner, middleware.CredentialSessionBearer, http.StatusConflict},
		} {
			r := withURLParams(sessionRequest(tc.id, method, "/", nil), "id", testWorkspaceID, "taskID", uuid.NewString(), "reviewID", uuid.NewString())
			r.Header.Set("X-Workspace-ID", testWorkspaceID)
			r.Header.Set("Authorization", "Bearer "+token)
			principal := middleware.Principal{CredentialType: tc.credential, UserID: tc.id, Client: auth.SessionClientLogin}
			r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), principal))
			w := httptest.NewRecorder()
			testHandler.ReviewOutbound(w, r)
			if w.Code != tc.expected || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s %s: got %d, want %d with no-store", method, tc.credential, w.Code, tc.expected)
			}
		}
	}
}
