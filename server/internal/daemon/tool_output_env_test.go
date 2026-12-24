package daemon

import (
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/tooloutput"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// The spool directory follows the task, including into a reused warm process.
func TestTaskEnvironmentNamesToolOutputDir(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	env := taskMulticaEnvironment(Task{ID: "t"}, "claude", "a", "tok", "cfg", "ws", "http://s", 1, 0, tempDir)
	if env[tooloutput.DirEnv] != filepath.Join(tempDir, "tool-output") {
		t.Fatalf("%s = %q", tooloutput.DirEnv, env[tooloutput.DirEnv])
	}
	if !agent.IsTaskEnvVolatileKey(tooloutput.DirEnv) {
		t.Fatal("a per-task directory must travel with the turn, not the pooled process")
	}
}
