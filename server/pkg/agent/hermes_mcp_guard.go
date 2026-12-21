package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Hermes logs a managed MCP server that fails to load and carries on, so the
// turn runs with zero MCP tools and reports success (RC-285). The guard reads
// every place Hermes reports such a failure: ACP stderr, stdout lines outside
// ACP frames, and the gateway and agent logs in the task's HERMES_HOME, where
// a gateway-hosted session writes them.

// hermesLogRecordRe matches the start of a Python logging record, with the
// level bracketed (stderr) or bare (Hermes' log files). It must match at
// column 0: an indented record is quoted output inside another record.
var hermesLogRecordRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}(?:,[0-9]+)? \[?([A-Z]+)\]? `)

// hermesMcpNamedRe finds a line about one named MCP server. A line naming a
// server Multica did not send is never a managed failure, whatever it says.
var hermesMcpNamedRe = regexp.MustCompile(`MCP server '([^']+)'`)

// hermesMcpNamedFailureRe is a named server failing to connect or to complete
// discovery.
var hermesMcpNamedFailureRe = regexp.MustCompile(`Failed to connect to MCP server '[^']+'|MCP server '[^']+' failed discovery`)

// hermesMcpLogFiles are the Hermes log files, relative to HERMES_HOME, that a
// gateway-hosted session reports MCP failures in.
var hermesMcpLogFiles = []string{"logs/gateway.log", "logs/agent.log"}

const hermesMcpGuardRemainsCap = 4096

// hermesMcpLogReadCap bounds one read of a log file.
const hermesMcpLogReadCap = 1 << 20

// hermesMcpGuard holds the outcome shared by every source it reads. The task
// error built from it carries server names and a fixed reason only, never
// Hermes output, which can contain URLs with credentials.
type hermesMcpGuard struct {
	mu      sync.Mutex
	managed map[string]bool
	reason  string
	servers []string
	trip    chan struct{}
	logMu   sync.Mutex // serializes log polls; never held with mu by the same caller first
	logs    []*hermesMcpLogTail
}

// hermesMcpFeed splits one source into lines. Each source keeps its own
// partial line and record state.
type hermesMcpFeed struct {
	g       *hermesMcpGuard
	remains []byte
	// skip is true for the rest of a record that cannot report a managed
	// failure: an INFO/DEBUG echo, or a record about an unmanaged server.
	skip bool
}

type hermesMcpLogTail struct {
	path   string
	offset int64
	feed   *hermesMcpFeed
}

// newHermesMcpGuard returns a guard for the ACP mcpServers array a run sends.
// Log files are read from their size at this call, so a failure an earlier
// run left in them is ignored.
func newHermesMcpGuard(servers []any, hermesHome string) *hermesMcpGuard {
	g := &hermesMcpGuard{trip: make(chan struct{})}
	g.setServers(servers)
	if hermesHome != "" {
		for _, name := range hermesMcpLogFiles {
			t := &hermesMcpLogTail{path: filepath.Join(hermesHome, name), feed: g.feed()}
			if info, err := os.Stat(t.path); err == nil {
				t.offset = info.Size()
			}
			g.logs = append(g.logs, t)
		}
	}
	return g
}

// setServers replaces the managed set with the servers actually sent to
// Hermes, after capability filtering.
func (g *hermesMcpGuard) setServers(servers []any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.managed = map[string]bool{}
	for _, raw := range servers {
		if entry, ok := raw.(map[string]any); ok {
			if name, _ := entry["name"].(string); name != "" {
				g.managed[name] = true
			}
		}
	}
}

func (g *hermesMcpGuard) feed() *hermesMcpFeed { return &hermesMcpFeed{g: g} }

func (f *hermesMcpFeed) Write(p []byte) (int, error) {
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	data := append(f.remains, p...)
	nl := strings.LastIndexByte(string(data), '\n')
	if nl < 0 {
		if len(data) > hermesMcpGuardRemainsCap {
			data = data[:0]
		}
		f.remains = append(f.remains[:0], data...)
		return len(p), nil
	}
	for _, line := range strings.Split(string(data[:nl]), "\n") {
		f.observe(strings.TrimSuffix(line, "\r"))
	}
	f.remains = append(f.remains[:0], data[nl+1:]...)
	return len(p), nil
}

// finalize classifies a last line that arrived without a newline. Call it
// once the source is drained.
func (f *hermesMcpFeed) finalize() {
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	if len(f.remains) > 0 {
		f.observe(strings.TrimRight(string(f.remains), "\r"))
		f.remains = f.remains[:0]
	}
}

// observe classifies one line. Caller holds g.mu.
func (f *hermesMcpFeed) observe(raw string) {
	g := f.g
	if g.reason != "" || len(g.managed) == 0 {
		return
	}
	if m := hermesLogRecordRe.FindStringSubmatch(raw); m != nil {
		f.skip = m[1] == "INFO" || m[1] == "DEBUG"
	}
	if f.skip {
		return
	}
	var reason string
	var servers []string
	if m := hermesMcpNamedRe.FindStringSubmatch(raw); m != nil {
		if !g.managed[m[1]] {
			f.skip = true
			return
		}
		if !hermesMcpNamedFailureRe.MatchString(raw) {
			return
		}
		reason, servers = "the connection or tool discovery failed", []string{m[1]}
	} else if strings.Contains(raw, "MCP event loop is not running") {
		reason = "the Hermes MCP event loop is not running"
	} else if strings.Contains(raw, "failed to register ACP MCP servers") {
		reason = "Hermes could not register them"
	} else {
		return
	}
	if servers == nil {
		for name := range g.managed {
			servers = append(servers, name)
		}
		sort.Strings(servers)
	}
	g.reason, g.servers = reason, servers
	close(g.trip)
}

// pollLogs feeds what the Hermes log files gained since the last poll.
func (g *hermesMcpGuard) pollLogs() {
	g.logMu.Lock()
	defer g.logMu.Unlock()
	for _, t := range g.logs {
		file, err := os.Open(t.path)
		if err != nil {
			continue
		}
		if info, err := file.Stat(); err == nil && info.Size() < t.offset {
			t.offset = 0 // rotated
		}
		if _, err := file.Seek(t.offset, io.SeekStart); err == nil {
			n, _ := io.Copy(t.feed, io.LimitReader(file, hermesMcpLogReadCap))
			t.offset += n
		}
		_ = file.Close()
	}
}

// finalizeLogs reads the logs one last time and classifies their last lines.
func (g *hermesMcpGuard) finalizeLogs() {
	g.pollLogs()
	for _, t := range g.logs {
		t.feed.finalize()
	}
}

// tripped is closed once a managed MCP failure has been seen.
func (g *hermesMcpGuard) tripped() <-chan struct{} { return g.trip }

// failure returns the task error for a seen managed MCP failure, if any.
func (g *hermesMcpGuard) failure() (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reason == "" {
		return "", false
	}
	return fmt.Sprintf("hermes could not load managed MCP server(s) %s: %s. The run stopped instead of continuing without their tools",
		strings.Join(g.servers, ", "), g.reason), true
}
