package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestManagedDraftReservation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX gh fixture")
	}
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repo/gh-auth" {
			http.NotFound(w, r)
			return
		}
		var req ghProxyAuthRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Draft == nil:
			_, _ = w.Write([]byte(`{"mode":"bot","token":"synthetic"}`))
		case req.Draft.Release != "":
			_, _ = w.Write([]byte(`{"mode":"draft","draft":{"checked":true}}`))
		default:
			if req.RepoURL != "https://github.com/example/product" || req.Draft.Head != "example:topic" || req.Draft.Base != "main" {
				t.Errorf("unexpected destination %+v", req)
			}
			reply := `{"mode":"draft","draft":{"checked":true,"id":"synthetic-id"}}`
			if attempts.Add(1) == 2 {
				reply = `{"mode":"draft","draft":{"checked":true,"existing_pr":11}}`
			}
			_, _ = w.Write([]byte(reply))
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	git := newProductRepo(t, filepath.Join(dir, "project"))
	git("checkout", "-qb", "topic")
	git("config", "branch.topic.gh-merge-base", "main")
	body := filepath.Join(dir, "body")
	fake := filepath.Join(dir, "gh")
	writeGHFixture(t, fake, `#!/bin/sh
body_file=
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--body-file" ]; then
    body_file=$2
    shift
  fi
  shift
done
if [ -n "$body_file" ]; then
  cat "$body_file" >> "$DRAFT_TEST_BODY"
fi
`)
	t.Setenv("DRAFT_TEST_BODY", body)
	t.Setenv("MULTICA_REAL_GH_PATH", fake)
	t.Setenv("MULTICA_GH_GUARD_DIR", "")
	t.Setenv("MULTICA_ISSUE_IDENTIFIER", "")
	t.Setenv("MULTICA_DAEMON_PORT", strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("MULTICA_TOKEN", "synthetic")
	t.Setenv(agent.ManagedGHProxyEnv, "1")
	args := []string{"pr", "create", "--draft", "-R", "example/product", "--body", "original text"}
	if err := runRepoGHProxy(nil, args); err != nil {
		t.Fatal(err)
	}
	if err := ghCmd.RunE(ghCmd, args); err != nil {
		t.Fatal(err)
	}
	if err := runRepoGHProxy(nil, []string{"pr", "list", "-R", "example/product"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(body)
	if err != nil || string(got) != "original text\n\n<!-- multica-draft-reservation:synthetic-id -->\n" || attempts.Load() != 2 {
		t.Fatalf("create payload = %q, reservations = %d, error = %v", got, attempts.Load(), err)
	}
}
