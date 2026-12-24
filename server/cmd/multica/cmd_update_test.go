package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunUpdateRejectsNonPositiveDownloadTimeout(t *testing.T) {
	orig := updateDownloadTimeout
	updateDownloadTimeout = 0
	t.Cleanup(func() { updateDownloadTimeout = orig })

	err := runUpdate(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "download timeout must be greater than zero") {
		t.Fatalf("runUpdate error = %v, want download timeout validation", err)
	}
}

// A fork build must never fall back to a public release: that would replace it
// with upstream. The install path itself is covered by cli.UpdateViaMirror.
func TestRunUpdateOnAForkBuildUsesOnlyTheServerMirror(t *testing.T) {
	const pinned = "0.17.2-20261224-2114"
	var status int
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"version":"` + pinned + `","source":"owner/fork","assets":[]}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_TOKEN", "test-token")
	t.Setenv("MULTICA_DAEMON_UPDATE_SOURCE", "")
	orig := version
	version = pinned
	t.Cleanup(func() { version = orig })

	daemonUpdateCmd.SetContext(context.Background())
	status = http.StatusServiceUnavailable
	err := runUpdate(daemonUpdateCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "public releases are not used") || !strings.Contains(err.Error(), "503") {
		t.Fatalf("unavailable mirror: error = %v, want a refusal with no fallback", err)
	}
	status = http.StatusOK
	if err := runUpdate(daemonUpdateCmd, nil); err != nil {
		t.Fatalf("already on the pinned build: %v", err)
	}
	if want := "/api/daemon/releases/manifest,/api/daemon/releases/manifest"; strings.Join(paths, ",") != want {
		t.Errorf("requests = %v, want only the manifest", paths)
	}
}
