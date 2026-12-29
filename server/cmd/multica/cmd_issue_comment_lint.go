package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// The installed STE pipeline exposes check(text) and returns true on a
// sentence-length finding. Use stdin so every CLI content source works.
func warnCommentReadability(ctx context.Context, content string) int {
	script := os.Getenv(agent.CommentLintScriptEnv)
	if !filepath.IsAbs(script) {
		return -1
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-I", "-X", "utf8", "-c",
		"import runpy,sys; sys.exit(runpy.run_path(sys.argv[1])['check'](sys.stdin.read()))", script)
	cmd.Env = []string{}
	cmd.Stdin = strings.NewReader(content)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = 100 * time.Millisecond
	output, err := cmd.Output()
	var exit *exec.ExitError
	warnings := strings.TrimSpace(string(output))
	if ctx.Err() != nil || stderr.Len() != 0 || (err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1 && warnings != "")) {
		return -1
	}
	if warnings == "" {
		return 0
	}
	for line := range strings.SplitSeq(warnings, "\n") {
		fmt.Fprintln(os.Stderr, "Writing warning:", line)
	}
	return strings.Count(warnings, "\n") + 1
}
