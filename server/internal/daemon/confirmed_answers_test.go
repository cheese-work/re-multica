package daemon

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

func TestConfirmedAnswersBlock(t *testing.T) {
	source := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", source, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(content string) {
		if err := os.WriteFile(filepath.Join(source, "a.go"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "a.go")
		git("commit", "-m", content)
	}
	git("init")
	commit("one")
	cache := repocache.New(t.TempDir(), slog.Default())
	// The answering member can have used a different daemon. The next run
	// must verify even before its own background repository sync finishes.
	d := &Daemon{repoCache: cache, logger: slog.Default()}
	answer := ConfirmedAnswer{Repo: source, Path: "a.go", BlobSHA: git("rev-parse", "HEAD:a.go"), Answer: "Keep it\nas is", SourceCommentID: "c1"}
	block := func(a ...ConfirmedAnswer) string {
		return d.confirmedAnswersBlock(context.Background(), Task{WorkspaceID: "ws", ConfirmedAnswers: a})
	}

	if got := block(answer); !strings.Contains(got, "# Confirmed answers") || !strings.Contains(got, "> Keep it\n> as is") || strings.Contains(got, "omitted") {
		t.Fatalf("current file: %q", got)
	}
	revoked := answer
	revoked.Answer = ""
	if got := block(revoked); strings.Contains(got, "Keep it") || !strings.Contains(got, "1 confirmed answer(s) omitted (1 revoked or edited)") {
		t.Fatalf("revoked: %q", got)
	}
	uncached := answer
	uncached.Repo = filepath.Join(source, "elsewhere")
	if got := block(uncached); strings.Contains(got, "Keep it") || !strings.Contains(got, "1 confirmed answer(s) omitted (1 could not verify file)") {
		t.Fatalf("unverifiable: %q", got)
	}
	large := answer
	large.Answer = strings.Repeat("x", maxConfirmedAnswerBytes)
	many := []ConfirmedAnswer{large}
	for range 8 {
		many = append(many, answer)
	}
	if got := block(many...); len(got) > maxConfirmedAnswerBytes || strings.Count(got, "> Keep it") != maxConfirmedAnswers {
		t.Fatalf("caps: %d bytes, %d entries", len(got), strings.Count(got, "> Keep it"))
	}

	// The upstream file changes after the cache was filled.
	commit("two")
	if got := block(answer); strings.Contains(got, "Keep it") || !strings.Contains(got, "1 confirmed answer(s) omitted (1 file changed)") {
		t.Fatalf("stale blob: %q", got)
	}
	// A successful earlier fetch cannot verify a file when the remote is down.
	answer.BlobSHA = git("rev-parse", "HEAD:a.go")
	if got := block(answer); !strings.Contains(got, "> Keep it") {
		t.Fatalf("updated file: %q", got)
	}
	if err := os.Rename(source, filepath.Join(t.TempDir(), "offline")); err != nil {
		t.Fatal(err)
	}
	if got := block(answer); strings.Contains(got, "Keep it") || !strings.Contains(got, "1 confirmed answer(s) omitted (1 could not verify file)") {
		t.Fatalf("unreachable remote: %q", got)
	}
}

func TestConfirmedAnswersFollowTheStablePrompt(t *testing.T) {
	task := Task{IssueID: "issue-1", PriorSessionID: "s"}
	base := BuildPrompt(task, "claude")
	got := BuildPrompt(task, "claude", WithConfirmedAnswers("# Confirmed answers\n\nx\n\n"))
	if !strings.HasPrefix(got, base) || !strings.HasSuffix(got, "# Confirmed answers\n\nx\n\n") {
		t.Fatalf("block must only be appended:\n%q\n%q", base, got)
	}
}
