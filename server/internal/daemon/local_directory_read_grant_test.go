package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAcquireLocalDirectoryLock_ReadGrants(t *testing.T) {
	for _, mode := range []string{"claim", "workspace cache", "policy off"} {
		t.Run(mode, func(t *testing.T) {
			var failures atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var report struct {
					Error         string `json:"error"`
					FailureReason string `json:"failure_reason"`
				}
				if !strings.HasSuffix(req.URL.Path, "/fail") || json.NewDecoder(req.Body).Decode(&report) != nil ||
					report.FailureReason != "local_directory_error" || !strings.Contains(report.Error, "GitHub read grants") {
					t.Errorf("unexpected local directory failure report: path=%s report=%+v", req.URL.Path, report)
				}
				failures.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			const daemonID = "read-grant-local"
			dir := t.TempDir()
			ref, err := json.Marshal(localDirectoryRef{LocalPath: dir, DaemonID: daemonID})
			if err != nil {
				t.Fatal(err)
			}
			d := New(Config{DaemonID: daemonID, ServerBaseURL: srv.URL}, discardLogger())
			d.client = NewClient(srv.URL)
			if mode == "workspace cache" {
				d.workspaces["ws"] = newWorkspaceState("ws", nil, "", nil,
					json.RawMessage(`{"github_read_grants":{"revision":1,"enabled":true}}`))
			}
			task := Task{ID: "read-grant-task", WorkspaceID: "ws", GitHubReadGrant: mode == "claim",
				ProjectResources: []ProjectResourceData{{ID: "local", ResourceType: localDirectoryResourceType, ResourceRef: ref}},
			}
			release, abort := d.acquireLocalDirectoryLockIfNeeded(t.Context(), task, discardLogger(), newTestTaskSlot(0))
			if release != nil {
				defer release()
			}
			if mode == "policy off" {
				if abort || release == nil || failures.Load() != 0 {
					t.Fatalf("policy off: abort=%v, lock=%v, failures=%d", abort, release != nil, failures.Load())
				}
				return
			}
			if !abort || release != nil || failures.Load() != 1 {
				t.Fatalf("policy on: abort=%v, lock=%v, failures=%d", abort, release != nil, failures.Load())
			}
		})
	}
}
