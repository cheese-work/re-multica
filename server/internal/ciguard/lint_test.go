package ciguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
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
