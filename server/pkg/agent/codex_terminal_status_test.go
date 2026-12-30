//go:build unix

package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestCodexTerminalStatusAfterProgress(t *testing.T) {
	for _, tc := range []struct{ name, status, want string }{
		{"completed", `,"status":"completed"`, "completed"},
		{"interrupted", `,"status":"interrupted"`, "aborted"},
		{"failed", `,"status":"failed"`, "failed"},
		{"missing", "", "failed"},
		{"in progress", `,"status":"inProgress"`, "failed"},
		{"unknown", `,"status":"unexpected"`, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeFakeCodexAppServer(t, `
read line
echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read line
read line
echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr"}}}'
read line
echo '{"jsonrpc":"2.0","id":3,"result":{}}'
echo '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"thr","turn":{"id":"turn"}}}'
echo '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr","turnId":"turn","item":{"type":"agentMessage","id":"msg","text":"Checking the build","phase":"commentary"}}}'
echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr","turn":{"id":"turn"`+tc.status+`}}}'
`)
			result, _ := executeFakeCodexCollectingMessages(t, path, ExecOptions{Timeout: 5 * time.Second}, 10*time.Second)
			if result.Status != tc.want || result.Output != "" || (tc.want == "failed" && strings.TrimSpace(result.Error) == "") {
				t.Fatalf("status=%q output=%q error=%q, want %s with no output", result.Status, result.Output, result.Error, tc.want)
			}
		})
	}
}

func TestCodexTerminalCyberPolicy(t *testing.T) {
	for _, terminal := range []string{
		`"method":"error","params":{"threadId":"thr","turnId":"turn","willRetry":false,"error":{"codexErrorInfo":"cyberPolicy","message":"Synthetic provider refusal","request_id":"req-fixture"}}`,
		`"method":"turn/completed","params":{"threadId":"thr","turn":{"id":"turn","status":"failed","error":{"message":"stream disconnected before completion","additionalDetails":"{\"type\":\"response.failed\",\"error\":{\"code\":\"cyber_policy\",\"request_id\":\"req-fixture\"}}"}}}`,
		`"method":"turn/completed","params":{"threadId":"thr","turn":{"id":"turn","status":"failed","error":{"code":"cyber_policy","request_id":"req-fixture"}}}`,
		`"method":"error","params":{"threadId":"thr","turnId":"turn","willRetry":true,"error":{"code":"cyber_policy","request_id":"req-fixture"}}`,
	} {
		path := writeFakeCodexAppServer(t, `
read line
echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read line
read line
echo '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"thr"}}}'
read line
echo '{"jsonrpc":"2.0","id":3,"result":{}}'
echo '{"jsonrpc":"2.0","method":"error","params":{"threadId":"thr","turnId":"turn","willRetry":false,"error":{"message":"stream disconnected before completion"}}}'
echo '{"jsonrpc":"2.0",`+terminal+`}'
echo '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr","turn":{"id":"turn","status":"completed"}}}'
`)
		result, _ := executeFakeCodexCollectingMessages(t, path, ExecOptions{Timeout: 5 * time.Second}, 10*time.Second)
		if got := taskfailure.Classify(result.Error); result.Status != "failed" || got != taskfailure.ReasonAgentProviderContentFilter || !strings.Contains(result.Error, "req-fixture") {
			t.Errorf("status=%q reason=%q error=%q for %s", result.Status, got, result.Error, terminal)
		}
	}
}
