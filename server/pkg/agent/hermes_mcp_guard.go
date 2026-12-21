package agent

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// hermesMcpLoopDownMarker is what Hermes raises when a session's MCP work runs
// after its MCP event loop has stopped. A session in this state holds none of
// its MCP tools and does not reconnect them on its own (RC-285).
const hermesMcpLoopDownMarker = "MCP event loop is not running"

// hermesMcpRegisterFailedMarker is Hermes' ACP adapter giving up on the
// session's mcpServers as a whole.
const hermesMcpRegisterFailedMarker = "failed to register ACP MCP servers"

// hermesMcpServerFailedRe matches Hermes naming one MCP server that failed to
// connect or to complete discovery. The quoted name is compared against the
// servers this run configured, so a broken server from the user's own Hermes
// profile cannot fail a Multica task.
var hermesMcpServerFailedRe = regexp.MustCompile(`(?:Failed to connect to MCP server|Editor MCP server) '([^']+)'`)

// hermesMcpGuardRemainsCap bounds the partial-line buffer, as in the
// dependency-sync watcher. Failure lines are short.
const hermesMcpGuardRemainsCap = 4096

// hermesMcpGuard watches Hermes stderr for the managed MCP servers of a run
// failing to load. Hermes logs these failures and carries on, so without the
// guard the turn runs with zero MCP tools and reports success. Safe for
// concurrent Write (stderr copier) and reads (run goroutine).
type hermesMcpGuard struct {
	managed map[string]bool

	mu      sync.Mutex
	remains []byte
	// skipping is true while the current log record is an INFO/DEBUG record,
	// so its continuation lines (echoed tool output) are skipped with it.
	skipping bool
	failure  string
	trip     chan struct{}
}

// newHermesMcpGuard returns a guard for the ACP mcpServers array a run sends.
func newHermesMcpGuard(servers []any) *hermesMcpGuard {
	g := &hermesMcpGuard{managed: map[string]bool{}, trip: make(chan struct{})}
	g.setServers(servers)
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

func (g *hermesMcpGuard) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	data := append(g.remains, p...)
	nl := strings.LastIndexByte(string(data), '\n')
	if nl < 0 {
		if len(data) > hermesMcpGuardRemainsCap {
			data = data[:0]
		}
		g.remains = append(g.remains[:0], data...)
		return len(p), nil
	}
	complete := string(data[:nl])
	g.remains = append(g.remains[:0], data[nl+1:]...)
	for _, line := range strings.Split(complete, "\n") {
		g.observe(strings.TrimSpace(strings.TrimSuffix(line, "\r")))
	}
	return len(p), nil
}

// observe classifies one stderr line. Caller holds g.mu.
func (g *hermesMcpGuard) observe(line string) {
	if line == "" || g.failure != "" || len(g.managed) == 0 {
		return
	}
	if m := acpLogRecordPrefixRe.FindStringSubmatch(line); m != nil {
		g.skipping = acpEchoLogLevels[m[1]]
	}
	if g.skipping {
		return
	}
	switch {
	case strings.Contains(line, hermesMcpLoopDownMarker), strings.Contains(line, hermesMcpRegisterFailedMarker):
	default:
		m := hermesMcpServerFailedRe.FindStringSubmatch(line)
		if m == nil || !g.managed[m[1]] {
			return
		}
	}
	if len(line) > acpMaxErrorLineLen {
		line = line[:acpMaxErrorLineLen]
	}
	g.failure = line
	close(g.trip)
}

// tripped is closed once a managed MCP failure has been seen.
func (g *hermesMcpGuard) tripped() <-chan struct{} {
	return g.trip
}

// failed reports the managed MCP failure, if one has been seen.
func (g *hermesMcpGuard) failed() (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failure, g.failure != ""
}

// errorMessage is the task error for a tripped guard.
func (g *hermesMcpGuard) errorMessage() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	names := make([]string, 0, len(g.managed))
	for name := range g.managed {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Sprintf("hermes could not load its managed MCP servers (%s), so the run stopped instead of continuing without their tools: %s",
		strings.Join(names, ", "), g.failure)
}
