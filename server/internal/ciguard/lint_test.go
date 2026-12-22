package ciguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestLintPollingFlagsTaughtWaits(t *testing.T) {
	text := strings.Join([]string{
		"# Skill",
		"",
		"Never run `gh run watch`; do not `sleep 60` either.",
		"",
		"To wait, run `gh pr checks 5 --watch`.",
		"",
		"```bash",
		"while true; do sleep 60; done",
		"gh pr checks 5",
		"```",
		"Then `sleep 5` and retry once.",
		"Or `gh -R owner/repo pr checks 5 --watch` for another repository.",
	}, "\n")
	var lines []int
	for _, f := range LintPolling(text) {
		lines = append(lines, f.Line)
		if f.Reason == "" {
			t.Errorf("line %d has no reason", f.Line)
		}
	}
	if want := []int{5, 8, 12}; !reflect.DeepEqual(lines, want) {
		t.Fatalf("flagged lines %v, want %v", lines, want)
	}
}

// Skills shipped in this repository must not teach agents to poll CI.
func TestRepositorySkillsDoNotTeachPolling(t *testing.T) {
	for _, root := range []string{"../service/builtin_skills", "../service/builtin_skills_legacy"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, f := range LintPolling(string(data)) {
				t.Errorf("%s:%d: %s", path, f.Line, f.Reason)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
}

var (
	inlineCode = regexp.MustCompile("`([^`]+)`")
	negation   = regexp.MustCompile(`(?i)\b(never|not|no|don't|avoid)\b`)
)

// Finding is one Markdown line that teaches agents to wait on CI.
type Finding struct {
	Line   int
	Reason string
}

// LintPolling returns the lines of a Markdown skill whose code waits on CI as
// CheckCommand refuses. Every line of fenced code counts. Inline code counts
// unless its line says not to run it ("never", "do not", ...).
func LintPolling(markdown string) []Finding {
	var findings []Finding
	fenced := false
	for i, line := range strings.Split(markdown, "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		code := []string{line}
		if !fenced {
			if negation.MatchString(line) {
				continue
			}
			code = nil
			for _, m := range inlineCode.FindAllStringSubmatch(line, -1) {
				code = append(code, m[1])
			}
		}
		for _, c := range code {
			if wait := findWait(c, 0); wait != "" {
				findings = append(findings, Finding{i + 1, "teaches an agent to wait on CI (" + wait + "); use `multica issue wakeup create --until-pr` instead"})
				break
			}
		}
	}
	return findings
}
