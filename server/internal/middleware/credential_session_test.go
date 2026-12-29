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

func TestAuthClassifiesPrimaryLoginSession(t *testing.T) {
	for _, tc := range []struct {
		client string
		want   bool
	}{
		{client: auth.SessionClientLogin, want: true},
		{client: auth.SessionClientLoginToken, want: true},
		{client: auth.SessionClientHandoff},
		{client: auth.SessionClientCLICode},
		{},
	} {
		t.Run(tc.client, func(t *testing.T) {
			claims := validClaims()
			claims[auth.SessionClientClaim] = tc.client
			handler := authMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				if got := IsPrimaryLoginSession(r.Context()); got != tc.want {
					t.Errorf("primary sign-in = %t, want %t", got, tc.want)
				}
			}))
			req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
			req.Header.Set("Authorization", "Bearer "+generateToken(claims, auth.JWTSecret()))
			handler.ServeHTTP(httptest.NewRecorder(), req)
		})
	}
}
