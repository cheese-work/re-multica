package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexInitializeOptsOutOfTurnDiff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	fake := writeFakeCodexAppServer(t, `
read line
printf '%s' "$line" > "$(dirname "$0")/initialize.json"
echo '{"id":1,"result":{}}'
read line
read line
echo '{"id":2,"result":{"thread":{"id":"thr-stream"}}}'
read line
echo '{"id":3,"result":{}}'
echo '{"method":"turn/completed","params":{"threadId":"thr-stream","turn":{"id":"turn-stream","status":"completed"}}}'
`)
	result := executeFakeCodex(t, fake, ExecOptions{Timeout: 5 * time.Second})
	if result.Status != "completed" {
		t.Fatalf("result: %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(fake), "initialize.json"))
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Params struct {
			Capabilities struct {
				OptOut []string `json:"optOutNotificationMethods"`
			} `json:"capabilities"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	if strings.Join(request.Params.Capabilities.OptOut, ",") != "turn/diff/updated" {
		t.Fatalf("missing diff opt-out: %s", data)
	}
}

func TestCodexExecuteSkipsOversizedNotification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	fake := writeFakeCodexAppServer(t, `
read line
echo '{"id":1,"result":{}}'
read line
read line
echo '{"id":2,"result":{"thread":{"id":"thr-stream"}}}'
read line
echo '{"id":3,"result":{}}'
printf '{"method":"turn/diff/updated","params":{"diff":"'
`+fmt.Sprintf("head -c %d /dev/zero | tr '\\0' 'x'\n", agentStreamMaxLineBytes+1024)+`
printf '"}}\n'
echo '{"method":"item/completed","params":{"threadId":"thr-stream","turnId":"turn-stream","item":{"type":"agentMessage","id":"msg","text":"survived"}}}'
echo '{"method":"turn/completed","params":{"threadId":"thr-stream","turn":{"id":"turn-stream","status":"completed"}}}'
`)
	var logs bytes.Buffer
	result, _ := executeFakeCodexCollectingMessagesWithConfig(t, fake, Config{Logger: slog.New(slog.NewTextHandler(&logs, nil))}, ExecOptions{Timeout: 5 * time.Second}, 5*time.Second)
	prefix := `{"method":"turn/diff/updated","params":{"diff":"`
	wantBytes := len(prefix) + agentStreamMaxLineBytes + 1024 + len("\"}}\n")
	if !strings.Contains(logs.String(), "method=turn/diff/updated") || !strings.Contains(logs.String(), fmt.Sprintf("bytes=%d", wantBytes)) {
		t.Fatalf("missing overflow metadata: %s", logs.String())
	}
	if result.Status != "completed" || result.Output != "survived" {
		t.Fatalf("oversized notification killed turn: %+v", result)
	}
}
