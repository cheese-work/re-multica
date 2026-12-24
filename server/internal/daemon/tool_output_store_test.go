package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/tooloutput"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// spoolOne saves one large output as a run in dir would, and returns its handle.
func spoolOne(t *testing.T, dir, text string) string {
	t.Helper()
	out, _ := tooloutput.Bound(dir, "success", text+strings.Repeat(" filler", 3000))
	_, rest, ok := strings.Cut(out.(string), "tool-output read ")
	if !ok {
		t.Fatalf("not saved: %.200s", out)
	}
	handle, _, _ := strings.Cut(rest, " ")
	return handle
}

func canRead(dir, handle string) bool {
	_, _, err := tooloutput.Read(dir, handle, 0, 10)
	return err == nil
}

func TestToolOutputStoreFollowsTheSession(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	open := func(agentID, session string) *toolOutputSession {
		t.Helper()
		s, err := openToolOutputSession(root, "claude", Task{WorkspaceID: "ws", AgentID: agentID, PriorSessionID: session})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	first := open("a", "")
	handle := spoolOne(t, first.dir, "one")
	first.settle("s1")

	resumed := open("a", "s1")
	if !canRead(resumed.dir, handle) {
		t.Fatal("the resumed session lost its handle")
	}
	if info, err := os.Stat(filepath.Join(resumed.dir, handle)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved file: %v, %v", info, err)
	}
	for name, other := range map[string]*toolOutputSession{
		"another agent": open("b", "s1"), "another session": open("a", "s2"), "a fresh session": open("a", ""),
	} {
		if canRead(other.dir, handle) {
			t.Errorf("%s read the handle", name)
		}
	}

	// The runtime started a new session instead of resuming s1. What this run
	// saved goes with the new session, and s1 keeps its own.
	later := spoolOne(t, resumed.dir, "two")
	resumed.settle("s3")
	if s := open("a", "s3"); !canRead(s.dir, later) || canRead(s.dir, handle) {
		t.Error("the new session must hold its own output only")
	}
	if s := open("a", "s1"); !canRead(s.dir, handle) || canRead(s.dir, later) {
		t.Error("the prior session must hold its own output only")
	}
}

func TestToolOutputStoreIsBounded(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s, err := openToolOutputSession(root, "claude", Task{WorkspaceID: "ws", AgentID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	age := func(handle string, d time.Duration) {
		if err := os.Chtimes(filepath.Join(s.dir, handle), now.Add(-d), now.Add(-d)); err != nil {
			t.Fatal(err)
		}
	}
	expired, older, newer := spoolOne(t, s.dir, "1"), spoolOne(t, s.dir, "2"), spoolOne(t, s.dir, "3")
	age(expired, toolOutputMaxAge+time.Minute)
	age(older, time.Hour)
	s.settle("s1")

	pruneToolOutputs(root, 1<<30, now)
	if canRead(s.dir, expired) || !canRead(s.dir, older) || !canRead(s.dir, newer) {
		t.Fatal("only the expired output must go")
	}
	pruneToolOutputs(root, 25000, now)
	if canRead(s.dir, older) || !canRead(s.dir, newer) {
		t.Fatal("the oldest output must go first above the size limit")
	}
	// Twice: removing the last output of a session renews its directory's age.
	pruneToolOutputs(root, 1<<30, now.Add(toolOutputMaxAge+time.Hour))
	pruneToolOutputs(root, 1<<30, now.Add(toolOutputMaxAge+time.Hour))
	if left, _ := os.ReadDir(filepath.Join(root, toolOutputStoreName)); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The directory follows the turn, including into a reused warm process.
func TestToolOutputDirTravelsWithTheTurn(t *testing.T) {
	t.Parallel()
	if !agent.IsTaskEnvVolatileKey(tooloutput.DirEnv) {
		t.Fatal("the directory would stay with the pooled process")
	}
}
