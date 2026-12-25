package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/multica-ai/multica/server/internal/auth"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type failingExecDB struct{ db.DBTX }

func (failingExecDB) Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("database is down")
}

// The web client ignores a failed logout and shows the login page, so a kept
// cookie would sign the person back in on reload.
func TestLogoutClearsCookiesWhenPushCleanupFails(t *testing.T) {
	t.Setenv("MULTICA_VAPID_PUBLIC_KEY", "test-public")
	t.Setenv("MULTICA_VAPID_PRIVATE_KEY", "test-private")
	t.Setenv("MULTICA_VAPID_SUBJECT", "mailto:test@example.test")
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": testUserID, "sid": "logout-failure", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	h := *testHandler
	h.Queries = db.New(failingExecDB{})
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: token})
	rec := httptest.NewRecorder()
	h.Logout(rec, req)

	cleared := false
	for _, c := range rec.Result().Cookies() {
		cleared = cleared || (c.Name == auth.AuthCookieName && c.MaxAge < 0)
	}
	if rec.Code != http.StatusOK || !cleared {
		t.Fatalf("logout = %d, auth cookie cleared = %v", rec.Code, cleared)
	}
}
