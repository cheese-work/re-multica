//go:build !windows

package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The folders model discovery makes must be ones the sweep can tie to this
// process. The fake runtimes record the folders they were started in.
func TestModelDiscoveryTempFoldersNameTheirOwner(t *testing.T) {
	newTestTempDir(t)
	t.Setenv("HOME", t.TempDir())
	record := filepath.Join(t.TempDir(), "dirs")
	acp := filepath.Join(t.TempDir(), "acp")
	writeTestExecutable(t, acp, []byte(fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$TEST_STATE_HOME" >> '%[1]s'
while IFS= read -r line; do
 id=$(printf '%%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
 printf '%%s\n' "$line" | sed -n 's/.*"cwd":"\([^"]*\)".*/\1/p' >> '%[1]s'
 printf '{"jsonrpc":"2.0","id":%%s,"result":{"sessionId":"s","models":{"currentModelId":"a","availableModels":[{"modelId":"a"}]}}}\n' "$id"
done
`, record)))
	if _, err := discoverACPModels(context.Background(), Command{Path: acp}, acpDiscoveryProvider{
		tmpdirPrefix: "multica-reasonix-discovery-", isolatedStateEnv: "TEST_STATE_HOME",
		strictErrors: true, timeout: 5 * time.Second,
	}); err != nil {
		t.Fatal(err)
	}
	zcode := filepath.Join(t.TempDir(), "zcode")
	writeTestExecutable(t, zcode, []byte(fmt.Sprintf("#!/bin/sh\npwd >> '%s'\n", record)))
	_, _ = discoverZcodeModels(context.Background(), Command{Path: zcode})

	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	dirs := strings.Fields(string(raw))
	if len(dirs) != 3 {
		t.Fatalf("recorded %v, want a state folder and two working folders", dirs)
	}
	for _, dir := range dirs {
		m := runTempName.FindStringSubmatch(filepath.Base(dir))
		if m == nil || m[1] != fmt.Sprint(os.Getpid()) {
			t.Errorf("%s does not name its owner", filepath.Base(dir))
		}
	}
}
