package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
)

// A signed-in JWT is marked as a login session, whatever the client claims
// about itself; a request Auth did not authenticate carries no mark.
func TestAuthMarksLoginSession(t *testing.T) {
	var marked bool
	handler := authMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		marked = IsLoginSession(r.Context())
	}))

	req := httptest.NewRequest("GET", "/api/me", nil)
	if IsLoginSession(req.Context()) {
		t.Fatal("an unauthenticated request must not read as a login session")
	}
	req.Header.Set("Authorization", "Bearer "+generateToken(validClaims(), auth.JWTSecret()))
	handler.ServeHTTP(httptest.NewRecorder(), req)
	if !marked {
		t.Fatal("a JWT request must be marked as a login session")
	}
}
