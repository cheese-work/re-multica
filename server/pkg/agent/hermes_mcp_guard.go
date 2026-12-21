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

// Hermes logs a managed MCP server that fails to load and carries on with zero
// MCP tools (RC-285). The guard reads ACP stderr, stdout outside ACP frames and
// the task HERMES_HOME logs. It is off unless the agent's custom_env sets
// hermesMcpGuardEnv.
const hermesMcpGuardEnv = "HERMES_MCP_LOAD_GUARD"

func hermesMcpGuardEnabled(env map[string]string) bool {
	switch strings.ToLower(strings.TrimSpace(env[hermesMcpGuardEnv])) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// hermesLogRecordRe matches a logging record start, level bracketed or bare,
// at column 0 only: an indented record is quoted inside another one.
var hermesLogRecordRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}(?:,[0-9]+)? \[?([A-Z]+)\]? `)

// hermesMcpNamedRe finds a named server; an unmanaged one is never a failure.
var hermesMcpNamedRe = regexp.MustCompile(`MCP server '([^']+)'`)

// hermesMcpNamedFailureRe is a named server failing to connect or discover.
var hermesMcpNamedFailureRe = regexp.MustCompile(`Failed to connect to MCP server '[^']+'|MCP server '[^']+' failed discovery`)

// hermesMcpLogFiles are where a gateway-hosted session logs MCP failures.
var hermesMcpLogFiles = []string{"logs/gateway.log", "logs/agent.log"}

const hermesMcpGuardRemainsCap, hermesMcpLogReadCap = 4096, 1 << 20 // bytes

// hermesMcpGuard is shared by every source. Its error carries server names and
// a fixed reason only, never Hermes output, which can hold credentials.
type hermesMcpGuard struct {
	enabled bool
	mu      sync.Mutex
	managed map[string]bool
	reason  string
	servers []string
	trip    chan struct{}
	logMu   sync.Mutex // serializes log polls; never held with mu by the same caller first
	logs    []*hermesMcpLogTail
}

// hermesMcpFeed splits one source into lines with its own record state.
type hermesMcpFeed struct {
	g       *hermesMcpGuard
	remains []byte
	// skip covers the rest of an INFO/DEBUG or unmanaged-server record.
	skip bool
}

type hermesMcpLogTail struct {
	path   string
	offset int64
	feed   *hermesMcpFeed
}

// newHermesMcpGuard returns a guard for a run's ACP mcpServers. Logs are read
// from their size now, so an earlier run's failure is ignored.
func newHermesMcpGuard(servers []any, env map[string]string) *hermesMcpGuard {
	g := &hermesMcpGuard{enabled: hermesMcpGuardEnabled(env), trip: make(chan struct{})}
	g.setServers(servers)
	if hermesHome := env["HERMES_HOME"]; g.enabled && hermesHome != "" {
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

// setServers sets the servers actually sent, after capability filtering. A
// disabled guard manages none, so it never trips.
func (g *hermesMcpGuard) setServers(servers []any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.managed = map[string]bool{}
	for _, raw := range servers {
		if !g.enabled {
			break
		}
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
	named := hermesMcpNamedRe.FindStringSubmatch(raw)
	if named != nil {
		if !g.managed[named[1]] {
			f.skip = true
			return
		}
		servers = []string{named[1]}
	}
	switch {
	case strings.Contains(raw, "MCP event loop is not running"):
		reason = "the Hermes MCP event loop is not running"
	case strings.Contains(raw, "failed to register ACP MCP servers"):
		reason = "Hermes could not register them"
	case named != nil && hermesMcpNamedFailureRe.MatchString(raw):
		reason = "the connection or tool discovery failed"
	default:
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

// tripped closes once a managed MCP failure is seen.
func (g *hermesMcpGuard) tripped() <-chan struct{} { return g.trip }

// failure returns the task error for a seen managed MCP failure, if any.
func (g *hermesMcpGuard) failure() (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return fmt.Sprintf("hermes could not load managed MCP server(s) %s: %s. The run stopped instead of continuing without their tools",
		strings.Join(g.servers, ", "), g.reason), g.reason != ""
}
