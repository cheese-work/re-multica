package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerPackageAnonymousDoesNotDisclose(t *testing.T) {
	t.Setenv("MULTICA_SERVER_PACKAGE", `{"installer_url":"https://files.example.test/install.sh"}`)
	h := testHandler
	for _, handler := range []http.HandlerFunc{h.GetConfig, h.GetServerPackage} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		if strings.Contains(w.Body.String(), "files.example.test") || strings.Contains(w.Body.String(), "server_package") {
			t.Fatalf("anonymous response disclosed package: %s", w.Body.String())
		}
	}
}

func TestServerPackageAuthenticated(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		status      int
		want        string
	}{
		{"unset", "", 200, `"server_package":null`},
		{"configured", `{"installer_url":"https://files.example.test/install.sh"}`, 200, "https://files.example.test/install.sh"},
		{"invalid", "invalid", 503, "server package unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_SERVER_PACKAGE", tc.value)
			req := httptest.NewRequest(http.MethodGet, "/api/runtime-package", nil)
			req.Header.Set("X-User-ID", testUserID)
			w := httptest.NewRecorder()
			testHandler.GetServerPackage(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("got %d %s", w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("private package must not be cached")
			}
		})
	}
}
