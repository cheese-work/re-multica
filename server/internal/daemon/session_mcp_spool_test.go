package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

// A managed MCP response reaches the model bounded and redacted, whatever the
// runtime, and its full text stays in the calling task's directory.
func TestSessionMCPProxySpoolsLargeToolResults(t *testing.T) {
	t.Parallel()

	const token = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	proxy := newDaemonSessionMCPProxy(true, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer proxy.Close()
	handler, _ := newPluginHookMCPHandler("task-1", []PluginHookTool{{InstallationID: "i", HookKey: "k", Name: "dump"}},
		func(context.Context, string, string, string, json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(token + " " + strings.Repeat("y", 30000))
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	addr, slot, err := proxy.AcquireFreshSlot()
	if err != nil {
		t.Fatal(err)
	}
	unbind, err := proxy.BindTurn(t.Context(), slot, "task-1", map[string]sessionMCPRoute{"plugins": {kind: sessionMCPRouteHandler, serverName: "plugins", handler: handler}})
	if err != nil {
		t.Fatal(err)
	}
	defer unbind()
	dir := filepath.Join(t.TempDir(), "tool-output")
	proxy.toolOutputDirs.Store("task-1", dir)

	call := func() string {
		t.Helper()
		resp, err := http.Post("http://"+addr+"/s/"+slot+"/plugins", "application/json",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dump","arguments":{}}}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d, %v", resp.StatusCode, err)
		}
		return string(body)
	}

	body := call()
	if len(body) > 4000 || strings.Contains(body, token) || !strings.Contains(body, "tool-output read ") {
		t.Fatalf("delivered %d bytes: %.300s", len(body), body)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("spool files = %v, %v", files, err)
	}
	if text, total, err := tooloutput.Read(dir, files[0].Name(), 0, 100); err != nil || total < 30000 || strings.Contains(text, token) {
		t.Fatalf("read %d chars: %v", total, err)
	}

	// Without a directory for the task, the response is delivered as it was.
	proxy.toolOutputDirs.Delete("task-1")
	if body := call(); len(body) < 30000 {
		t.Fatalf("delivered %d bytes", len(body))
	}
}

func TestSessionMCPProxyPassesShortResponsesThrough(t *testing.T) {
	t.Parallel()

	const reply = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`
	recorder := httptest.NewRecorder()
	serveSpooled(recorder, httptest.NewRequest(http.MethodPost, "/", nil), t.TempDir(), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "s1")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(reply))
	})
	if recorder.Code != http.StatusAccepted || recorder.Body.String() != reply || recorder.Header().Get("Mcp-Session-Id") != "s1" {
		t.Fatalf("got %d %v %s", recorder.Code, recorder.Header(), recorder.Body)
	}
}

// An event stream reaches the agent as it is produced, not when it ends.
func TestSessionMCPProxyStreamsEvents(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveSpooled(w, r, t.TempDir(), func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: first\n\n")
			<-release
			_, _ = io.WriteString(w, "data: last\n\n")
		})
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	defer close(release)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no response while the stream was open: %v", err)
	}
	defer resp.Body.Close()
	first := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "data: first\n\n" {
		t.Fatalf("read %q, %v", first, err)
	}
}
