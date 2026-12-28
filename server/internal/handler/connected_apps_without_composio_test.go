package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/connectedapps"
)

// Without a Composio key a Composio-backed app is refused, and the native and
// remote apps keep working, disconnect included.
func TestConnectedAppsWithoutComposio(t *testing.T) {
	f := newRemoteAppsFixture(t, func(cfg *connectedapps.Config) { cfg.Composio = nil })
	f.h.Composio = nil

	if loc := f.connect(t, testUserID); !strings.Contains(loc, "connected=mobbin") {
		t.Fatalf("callback redirect = %q", loc)
	}
	call := func(handle http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handle(w, req)
		return w
	}
	gmail := map[string]string{"toolkit_slug": "gmail"}
	w := call(f.h.ListAppCatalog, appsReqAs(t, testUserID, http.MethodGet, "/api/apps/catalog", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"slug":"mobbin"`) || strings.Contains(w.Body.String(), `"slug":"gmail"`) {
		t.Fatalf("catalog: %d %s", w.Code, w.Body.String())
	}
	for name, got := range map[string]*httptest.ResponseRecorder{
		"team connect":     call(f.h.ConnectTeamApp, appsReqAs(t, testUserID, http.MethodPost, "/api/apps/team/connect", gmail)),
		"personal connect": call(f.h.ConnectPersonalApp, appsReqAs(t, testUserID, http.MethodPost, "/api/apps/personal/connect", gmail)),
		"tools":            call(f.h.ListAppTools, appsReqAs(t, testUserID, http.MethodGet, "/api/apps/tools?toolkit_slug=gmail", nil)),
	} {
		if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "apps_not_configured") {
			t.Errorf("%s: %d %s, want apps_not_configured", name, got.Code, got.Body.String())
		}
	}

	var id string
	dbfx.QueryRow(t, `SELECT id FROM remote_app_connection WHERE owner_id = $1 AND app_slug = 'mobbin'`, testUserID).Scan(&id)
	for name, handle := range map[string]http.HandlerFunc{"impact": f.h.GetComposioConnectionImpact, "disconnect": f.h.DeleteComposioConnection} {
		w := call(handle, withURLParam(appsReqAs(t, testUserID, http.MethodGet, "/api/integrations/composio/connections/"+id, nil), "id", id))
		if w.Code >= http.StatusMultipleChoices {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}
