package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/netutil"
)

// Identity comes from the admitted launch, never from an HTTP request.
type Identity struct {
	WorkspaceID string `json:"workspace_id"`
	RuntimeID   string `json:"runtime_id"`
	TaskID      string `json:"task_id"`
	AgentID     string `json:"agent_id"`
	IssueID     string `json:"issue_id"`
	Generation  string `json:"generation"`
	Workdir     string `json:"workdir"`
}

// Record is sent through FD 3 and is also served on the host-only control socket.
type Record struct {
	Identity
	Version    int    `json:"version"`
	SocketPath string `json:"socket_path"`
	Device     uint64 `json:"device"`
	Inode      uint64 `json:"inode"`
}

type Gateway struct {
	Provider   string
	Origin     string
	Credential string
	Roots      *x509.CertPool
}

type Launch struct {
	Record Record
	cancel context.CancelFunc
	done   chan struct{}
}

func (l *Launch) Done() <-chan struct{} { return l.done }

func (l *Launch) Close() {
	l.cancel()
	<-l.done
}

// Start provisions two private sockets until parent is canceled or Close is called.
// Bind only Record.SocketPath into the isolated run.
func Start(parent context.Context, root, workspacesRoot string, id Identity, gateway Gateway, routes ...Routes) (*Launch, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(workspacesRoot, root)
	if err != nil || !canonicalDir(workspacesRoot) ||
		(rel != ".." && !strings.HasPrefix(rel, "../")) || !canonicalDir(root) ||
		!canonicalDir(id.Workdir) {
		return nil, errors.New("invalid broker or workspace directory")
	}
	info, err := os.Stat(root)
	if err != nil || info.Mode().Perm() != 0o700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, errors.New("broker root must be private to the runtime user")
	}
	work, err := filepath.Rel(workspacesRoot, id.Workdir)
	if err != nil || work == "." || work == ".." || strings.HasPrefix(work, "../") ||
		id.TaskID == "" || id.WorkspaceID == "" || id.RuntimeID == "" || id.AgentID == "" || id.Generation == "" {
		return nil, errors.New("missing launch identity or workdir")
	}
	model, transport, err := modelHandler(id, gateway)
	if err != nil {
		return nil, err
	}
	if len(routes) > 1 {
		return nil, errors.New("expected at most one set of broker routes")
	}
	dataHandler := model
	closeRoutes := func() {}
	if len(routes) == 1 {
		routeTransport := transport.Clone()
		routeTransport.TLSClientConfig.RootCAs = nil
		dataHandler = additionalRoutes(id, routes[0], routeTransport, model)
		closeRoutes = routeTransport.CloseIdleConnections
	}
	dir, err := os.MkdirTemp(root, "run-")
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.Remove(dir)
		}
	}()
	socketPath := filepath.Join(dir, "data")
	data, err := listen(socketPath)
	if err != nil {
		return nil, err
	}
	info, err = os.Lstat(socketPath)
	if err != nil {
		data.Close()
		return nil, err
	}
	st := info.Sys().(*syscall.Stat_t)
	record := Record{id, 1, socketPath, uint64(st.Dev), st.Ino}
	payload, err := json.Marshal(record)
	if err != nil || len(payload) > 8192 {
		data.Close()
		return nil, errors.New("launch record exceeds limit")
	}
	control, err := listen(filepath.Join(dir, "control"))
	if err != nil {
		data.Close()
		return nil, err
	}

	ctx, cancel := context.WithCancel(parent)
	launch := &Launch{Record: record, cancel: cancel, done: make(chan struct{})}
	serve := func(listener net.Listener, handler http.Handler) *http.Server {
		server := &http.Server{
			Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
			WriteTimeout: 10 * time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
			BaseContext: func(net.Listener) context.Context { return ctx },
		}
		go func() {
			_ = server.Serve(netutil.LimitListener(listener, 32))
			cancel()
		}()
		return server
	}
	dataServer := serve(data, dataHandler)
	controlServer := serve(control, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.RequestURI != "/ready" || ctx.Err() != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	go func() {
		<-ctx.Done()
		dataServer.Close()
		controlServer.Close()
		data.Close()
		control.Close()
		transport.CloseIdleConnections()
		closeRoutes()
		_ = os.Remove(dir)
		close(launch.done)
	}()
	started = true
	return launch, nil
}

func canonicalDir(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || real != path || filepath.Clean(path) != path {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func listen(path string) (*net.UnixListener, error) {
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err == nil {
		if err = os.Chmod(path, 0o600); err != nil {
			socket.Close()
		}
	}
	return socket, err
}

func modelHandler(id Identity, gateway Gateway) (http.Handler, *http.Transport, error) {
	origin, err := url.Parse(gateway.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" ||
		gateway.Credential == "" || (gateway.Provider != "codex" && gateway.Provider != "claude") {
		return nil, nil, errors.New("invalid model gateway")
	}
	transport := &http.Transport{
		DialContext:     (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{RootCAs: gateway.Roots}, TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second, IdleConnTimeout: 30 * time.Second,
		MaxResponseHeaderBytes: 32 << 10, DisableCompression: true,
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		status := http.StatusForbidden
		defer func() {
			slog.Debug("isolated egress", "task", id.TaskID, "route", "model", "status", status)
		}()
		path, query, hasQuery := strings.Cut(r.RequestURI, "?")
		path, ok := strings.CutPrefix(path, "/model")
		beta := gateway.Provider == "claude" && r.Method == http.MethodPost && query == "beta=true"
		if !ok || r.Context().Err() != nil || r.Header.Get("Upgrade") != "" ||
			!allowedModelRequest(gateway.Provider, r.Method, path) || (hasQuery && !beta) ||
			(r.Method == http.MethodGet && r.ContentLength != 0) {
			http.Error(w, "egress route denied", status)
			return
		}
		const maxBody = 32 << 20
		if r.ContentLength > maxBody {
			status = http.StatusRequestEntityTooLarge
			http.Error(w, "model request too large", status)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 9*time.Minute)
		defer cancel()
		target := *origin
		target.Path = path
		target.RawQuery = query
		var body io.Reader
		if r.Method == http.MethodPost {
			body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body)
		if err != nil {
			status = http.StatusBadGateway
			http.Error(w, "model gateway unavailable", status)
			return
		}
		for _, key := range []string{"Accept", "Content-Type", "Anthropic-Version", "Anthropic-Beta"} {
			req.Header[key] = r.Header.Values(key)
		}
		if gateway.Provider == "claude" {
			req.Header.Set("X-Api-Key", gateway.Credential)
		} else {
			req.Header.Set("Authorization", "Bearer "+gateway.Credential)
		}
		res, err := transport.RoundTrip(req)
		status = http.StatusBadGateway
		if err != nil {
			http.Error(w, "model gateway unavailable", status)
			return
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			if res.StatusCode >= 400 && res.StatusCode <= 599 {
				status = res.StatusCode
			}
			if status == http.StatusTooManyRequests || status == 529 {
				value := res.Header.Get("Retry-After")
				if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
					w.Header().Set("Retry-After", strconv.FormatUint(seconds, 10))
				} else if at, err := http.ParseTime(value); err == nil {
					w.Header().Set("Retry-After", at.UTC().Format(http.TimeFormat))
				}
			}
			http.Error(w, "model gateway rejected the request", status)
			return
		}
		media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if media != "application/json" && media != "text/event-stream" {
			http.Error(w, "unexpected model response", status)
			return
		}
		status = res.StatusCode
		w.Header().Set("Content-Type", media)
		w.WriteHeader(status)
		if _, err := io.Copy(flushWriter{w}, res.Body); err != nil {
			panic(http.ErrAbortHandler) // a truncated upstream stream is not a complete response
		}
	}
	return http.HandlerFunc(handler), transport, nil
}

func allowedModelRequest(provider, method, path string) bool {
	switch method {
	case http.MethodGet:
		return path == "/v1/models"
	case http.MethodPost:
		if provider == "codex" {
			return path == "/v1/responses"
		}
		return path == "/v1/messages" || path == "/v1/messages/count_tokens"
	default:
		return false
	}
}

type flushWriter struct{ http.ResponseWriter }

func (w flushWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err == nil {
		err = http.NewResponseController(w.ResponseWriter).Flush()
	}
	return n, err
}
