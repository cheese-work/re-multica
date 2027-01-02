package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexCompactionLoop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}

	for _, tc := range []struct {
		name, between string
		interrupted   bool
	}{
		{name: "back-to-back", interrupted: true},
		{name: "completed tools", between: shellCompletedTools(12)},
		{name: "new model output", between: `echo '{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{"threadId":"thr-compact","turnId":"turn-compact","itemId":"comment","delta":"Found the failing caller."}}'` + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interruptMarker := filepath.Join(t.TempDir(), "interrupt")
			finish := `echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-compact","turn":{"id":"turn-compact","status":"completed"}}}'` + "\n" + `read line || :` + "\n"
			if tc.interrupted {
				finish = `read line` + "\n" +
					`case "$line" in *turn/interrupt*) echo interrupted > ` + interruptMarker + `;; esac` + "\n" +
					`echo '{"jsonrpc":"2.0","id":4,"result":{}}'` + "\n" +
					`echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-compact","turn":{"id":"turn-compact","status":"cancelled"}}}'` + "\n"
			}
			fakePath := writeFakeCodexAppServer(t, ""+
				`read line`+"\n"+
				`echo '{"jsonrpc":"2.0","id":1,"result":{}}'`+"\n"+
				`read line`+"\n"+
				`read line`+"\n"+
				`echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr-compact"}}}'`+"\n"+
				`read line`+"\n"+
				`echo '{"jsonrpc":"2.0","id":3,"result":{}}'`+"\n"+
				`echo '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"thr-compact","turn":{"id":"turn-compact"}}}'`+"\n"+
				`echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-compact","turnId":"turn-compact","item":{"type":"contextCompaction","id":"cmd-1"}}}'`+"\n"+
				tc.between+
				`echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-compact","turnId":"turn-compact","item":{"type":"contextCompaction","id":"cmd-2"}}}'`+"\n"+finish)

			result, _ := executeFakeCodexCollectingMessages(t, fakePath, ExecOptions{
				Timeout:              5 * time.Second,
				TurnInterruptTimeout: 200 * time.Millisecond,
			}, 3*time.Second)
			if tc.interrupted {
				if result.Status != "failed" || !result.CompactionLoop || !strings.Contains(result.Error, "without progress") {
					t.Fatalf("expected compaction stop: %+v", result)
				}
				if _, err := os.Stat(interruptMarker); err != nil {
					t.Fatalf("missing turn/interrupt: %v", err)
				}
			} else if result.Status != "completed" || result.CompactionLoop {
				t.Fatalf("productive turn did not complete: %+v", result)
			}
		})
	}
}

func shellCompletedTools(count int) string {
	var script strings.Builder
	for i := range count {
		for _, event := range []string{"started", "completed"} {
			fmt.Fprintf(&script, `echo '{"jsonrpc":"2.0","method":"item/%s","params":{"threadId":"thr-compact","turnId":"turn-compact","item":{"type":"commandExecution","id":"tool-%d","status":"completed"}}}'`+"\n", event, i)
		}
	}
	return script.String()
}
