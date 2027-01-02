package handler

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/middleware"
)

func TestGA4AccessSessionAndStorage(t *testing.T) {
	f := newRemoteAppsFixture(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "connector@example.test", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	t.Setenv("MULTICA_GA4_SERVICE_ACCOUNT_JSON", string(raw))
	t.Setenv("MULTICA_GA4_WORKSPACE_ID", testWorkspaceID)
	calls := 0
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	http.DefaultTransport = googleRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		switch req.URL.Host {
		case "oauth2.googleapis.com":
			resp := googleResponse(req, 200, `{"access_token":"ya29.fixture","token_type":"Bearer","expires_in":3600}`)
			resp.Header.Set("Content-Type", "application/json")
			return resp, nil
		case "analyticsadmin.googleapis.com":
			return googleResponse(req, 200, `{"accountSummaries":[{"account":"accounts/1","propertySummaries":[{"property":"properties/2","displayName":"Demo"}]}]}`), nil
		default:
			t.Fatalf("unexpected request")
			return nil, nil
		}
	})
	f.h.GA4 = connectedapps.GA4FromEnv()
	request := func(user, source string, login bool, want int) {
		req := appsReqAs(t, user, "GET", "/api/apps/team/ga4/access", nil)
		if login {
			req = withPrimaryLogin(req)
		} else {
			req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: middleware.CredentialPAT}))
		}
		req.Header.Set("X-Actor-Source", source)
		w := httptest.NewRecorder()
		f.h.CheckGA4Access(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "Demo") != (want == 200) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	}
	points := func() int {
		var count int
		if err := testPool.QueryRow(t.Context(), "SELECT count(*) FROM metric_point WHERE workspace_id=$1", testWorkspaceID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := points()
	request(testUserID, "task_token", true, 403)
	request(testUserID, "", false, 403)
	request(f.member, "", true, 403)
	if calls != 0 {
		t.Fatal("Google called before authorization")
	}
	member, _ := ctxMember(appsReqAs(t, f.member, "GET", "/", nil).Context())
	if _, err := testPool.Exec(t.Context(), "INSERT INTO team_connection_access(member_id, enabled, revision) VALUES ($1,true,1)", member.ID); err != nil {
		t.Fatal(err)
	}
	request(f.member, "task_token", true, 403)
	request(f.member, "", false, 403)
	if calls != 0 {
		t.Fatal("non-browser credential reached Google")
	}
	request(f.member, "", true, 200)
	if _, err := testPool.Exec(t.Context(), "UPDATE team_connection_access SET enabled=false, revision=2 WHERE member_id=$1", member.ID); err != nil {
		t.Fatal(err)
	}
	beforeRevokeCheck := calls
	request(f.member, "", true, 403)
	if calls != beforeRevokeCheck {
		t.Fatal("revoked member reached Google")
	}
	request(testUserID, "", true, 200)
	f.h.ConnectedApps.CollectConnectorMetrics(t.Context())
	if points() != before || calls != 3 {
		t.Fatal("unexpected storage or upstream calls")
	}
}
