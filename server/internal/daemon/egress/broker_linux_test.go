package egress

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModelThroughTaskSocket(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "{}" || r.URL.RequestURI() != "/v1/responses" ||
			r.Header.Get("Authorization") != "Bearer fixture-host-marker" ||
			r.Header.Get("Cookie") != "" || r.Header.Get("X-Workspace-Id") != "" {
			t.Error("unexpected request at the TLS gateway")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", "fixture-host-marker")
		io.WriteString(w, "data: ok\n\n")
	}))
	defer upstream.Close()
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	parent := shortRoot(t)
	workspaces := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := os.Mkdir(workspaces+"/work", 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := Start(ctx, parent, workspaces, Identity{
		WorkspaceID: "ws", RuntimeID: "runtime", TaskID: "task", AgentID: "agent",
		Workdir: workspaces + "/work", Generation: "attempt-1",
	}, Gateway{Provider: "codex", Origin: upstream.URL, Credential: "fixture-host-marker", Roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	defer launch.Close()
	info, err := os.Lstat(launch.Record.SocketPath)
	if err != nil || info.Mode().Perm() != 0o600 || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket permissions: %v, %v", info, err)
	}
	request, _ := http.NewRequest(http.MethodPost, "http://local/model/v1/responses", strings.NewReader("{}"))
	request.Header.Set("Authorization", "Bearer placeholder")
	request.Header.Set("Cookie", "untrusted")
	request.Header.Set("X-Workspace-Id", "untrusted")
	client := unixClient(launch.Record.SocketPath)
	denied, err := client.Post("http://local/model/v1/responses?beta=true", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	denied.Body.Close()
	if denied.StatusCode != http.StatusForbidden {
		t.Fatalf("Codex beta query got %d", denied.StatusCode)
	}
	res, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || string(body) != "data: ok\n\n" ||
		res.Header.Get("Set-Cookie") != "" || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("unexpected response: %v, %q, %v", res.Status, body, err)
	}
	cancel()
	select {
	case <-launch.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("launch did not close")
	}
	if _, err := os.Lstat(launch.Record.SocketPath); !os.IsNotExist(err) {
		t.Fatalf("socket survived cancellation: %v", err)
	}
	if _, err := client.Get("http://local/model/v1/models"); err == nil {
		t.Fatal("old socket still answers")
	}
}

func shortRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "eg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Clean(dir)
}

func unixClient(path string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
}

func TestPolicyAndControlIsolation(t *testing.T) {
	const first, second = "marker-first", "marker-second"
	hits := make(chan string, 8)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- r.Header.Get("X-Api-Key")
		if r.URL.RawQuery == "beta=true" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(r.URL.RequestURI())
			return
		}
		if r.Method == http.MethodGet {
			if r.Header.Get("X-Api-Key") == second {
				w.Header().Set("Retry-After", "24")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Location", "https://blocked.invalid/")
			w.WriteHeader(http.StatusFound)
			io.WriteString(w, first)
			return
		}
		if r.Header.Get("X-Api-Key") == first {
			w.Header().Set("Retry-After", first)
			w.WriteHeader(529)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, second)
	}))
	defer upstream.Close()
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	parent, workspaces := shortRoot(t), t.TempDir()
	work := filepath.Join(workspaces, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	start := func(task, key string) *Launch {
		t.Helper()
		id := Identity{WorkspaceID: "ws", RuntimeID: "runtime", TaskID: task,
			AgentID: "agent", Generation: "attempt", Workdir: work}
		launch, err := Start(context.Background(), parent, workspaces, id, Gateway{
			Provider: "claude", Origin: upstream.URL, Credential: key, Roots: roots,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(launch.Close)
		return launch
	}
	a, b := start("a", first), start("b", second)
	if a.Record.SocketPath == b.Record.SocketPath {
		t.Fatal("launches share a socket")
	}
	check := func(client *http.Client, method, path string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://local"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		retryAfter := ""
		if status == http.StatusTooManyRequests {
			retryAfter = "24"
		}
		if got := res.Header.Get("Retry-After"); got != retryAfter {
			t.Errorf("status %d: Retry-After = %q, want %q", status, got, retryAfter)
		}
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || res.Header.Get("Location") != "" ||
			strings.Contains(string(body), first) || strings.Contains(string(body), second) {
			t.Fatalf("%s %s got %s (%v)", method, path, res.Status, err)
		}
		return body
	}
	clientA, clientB := unixClient(a.Record.SocketPath), unixClient(b.Record.SocketPath)
	for _, path := range []string{"/ready", "/multica/api/issues/a", "/model/v1/responses", "/model/v1/messages?unknown=1",
		"/model/v1/messages?beta=false", "/model/v1/messages?beta=true&other=1",
		"/model/v1/messages?beta=true&beta=true", "/model/v1/messages?",
		"/model/v1/responses?beta=true"} {
		check(clientA, http.MethodPost, path, http.StatusForbidden)
	}
	check(clientA, http.MethodConnect, "/model/v1/models", http.StatusForbidden)
	check(clientA, http.MethodGet, "/model/v1/models?beta=true", http.StatusForbidden)
	select {
	case <-hits:
		t.Fatal("a denied route reached the upstream")
	default:
	}
	control := unixClient(filepath.Join(filepath.Dir(a.Record.SocketPath), "control"))
	var record Record
	if err := json.Unmarshal(check(control, http.MethodGet, "/ready", http.StatusOK), &record); err != nil || record != a.Record {
		t.Fatalf("host control record differs (%v)", err)
	}
	for _, path := range []string{"/v1/messages?beta=true", "/v1/messages/count_tokens?beta=true"} {
		body := check(clientB, http.MethodPost, "/model"+path, http.StatusOK)
		var actual string
		if err := json.Unmarshal(body, &actual); err != nil || actual != path {
			t.Fatalf("gateway received %q, want %q (%v)", actual, path, err)
		}
		if <-hits != second {
			t.Fatal("beta request used the wrong launch credential")
		}
	}
	check(clientA, http.MethodGet, "/model/v1/models", http.StatusBadGateway)
	check(clientB, http.MethodPost, "/model/v1/messages", http.StatusUnauthorized)
	check(clientB, http.MethodGet, "/model/v1/models", http.StatusTooManyRequests)
	check(clientA, http.MethodPost, "/model/v1/messages", 529)
	for _, want := range []string{first, second, second, first} {
		if <-hits != want {
			t.Fatal("request used the wrong launch credential")
		}
	}
}

func TestStreamAndCancel(t *testing.T) {
	finished := make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	workspaces := t.TempDir()
	work := filepath.Join(workspaces, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := Start(context.Background(), shortRoot(t), workspaces, Identity{
		TaskID: "task", WorkspaceID: "ws", RuntimeID: "runtime", AgentID: "agent",
		Generation: "attempt", Workdir: work,
	}, Gateway{Provider: "codex", Origin: upstream.URL, Credential: "stream-marker", Roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	defer launch.Close()
	res, err := unixClient(launch.Record.SocketPath).Post("http://local/model/v1/responses",
		"application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	line, err := bufio.NewReader(res.Body).ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("stream did not deliver before EOF: %q, %v", line, err)
	}
	launch.Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the upstream request survived launch cancellation")
	}
}
