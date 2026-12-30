package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexInterruptsCompactionLoop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}

	interruptMarker := filepath.Join(t.TempDir(), "interrupt")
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
		`echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-compact","turnId":"turn-compact","item":{"type":"contextCompaction","id":"cmd-2"}}}'`+"\n"+
		`read line`+"\n"+
		`echo interrupted > `+interruptMarker+"\n"+
		`echo '{"jsonrpc":"2.0","id":4,"result":{}}'`+"\n"+
		`echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-compact","turn":{"id":"turn-compact","status":"cancelled"}}}'`+"\n")

	result, _ := executeFakeCodexCollectingMessages(t, fakePath, ExecOptions{
		Timeout:              5 * time.Second,
		TurnInterruptTimeout: 200 * time.Millisecond,
	}, 3*time.Second)
	if result.Status != "failed" || !strings.Contains(result.Error, "compacted twice") {
		t.Fatalf("expected compaction stop: %+v", result)
	}
	if _, err := os.Stat(interruptMarker); err != nil {
		t.Fatalf("Codex turn was not interrupted after the second compaction: %v", err)
	}
}
