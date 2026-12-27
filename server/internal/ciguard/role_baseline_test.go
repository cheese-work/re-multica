package ciguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// Track role-bearing source lines, including declarations and split expressions,
// so aliases and multiline comparisons cannot silently extend the old policy.
var roleSource = regexp.MustCompile(`(?i)\brole\b|roleAllowed|IsGuestRole|IsManagerRole|RequireWorkspaceRole|IsWorkspaceAdmin|roleRank|["'](?:owner|admin|guest)["']`)

func roleLines(data string) map[string]int {
	out := map[string]int{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "//") || strings.HasPrefix(line, "--") || strings.HasPrefix(line, "*") || !roleSource.MatchString(line) {
			continue
		}
		sum := sha256.Sum256([]byte(strings.Join(strings.Fields(line), " ")))
		out[hex.EncodeToString(sum[:])]++
	}
	return out
}

func TestRoleBaseline(t *testing.T) {
	raw, err := os.ReadFile("role_baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	baseline := map[string]map[string]int{}
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean("../../..")
	actual := map[string]map[string]int{}
	for _, dir := range []string{"server", "packages", "apps/web", "apps/desktop", "apps/mobile"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path == filepath.Join(root, "server/internal/capability") {
					return filepath.SkipDir
				}
				switch d.Name() {
				case "node_modules", ".next", "generated", "migrations":
					return filepath.SkipDir
				}
				return nil
			}
			ext := filepath.Ext(path)
			if ext != ".go" && ext != ".sql" && ext != ".ts" && ext != ".tsx" {
				return nil
			}
			for _, suffix := range []string{"_test.", ".test.", ".spec."} {
				if strings.Contains(d.Name(), suffix) {
					return nil
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines := roleLines(string(data))
			if len(lines) > 0 {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				actual[filepath.ToSlash(rel)] = lines
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for path, lines := range actual {
		for hash, count := range lines {
			if count > baseline[path][hash] {
				t.Errorf("new role-dependent source in %s; use capability.Can", path)
			}
		}
	}
	// Deleted checks must be removed from the baseline; it only shrinks.
	for path, lines := range baseline {
		for hash, count := range lines {
			if count > actual[path][hash] {
				t.Errorf("shrink stale role baseline in %s", path)
			}
		}
	}
}

func TestRoleScanner(t *testing.T) {
	for _, source := range []string{`if m.Role == "admin" {}`, "if (viewer.role\n === 'guest') {}", `roleAllowed(role, "owner", "admin")`, `WHERE m.role IN ('owner', 'admin')`, `case "owner":`} {
		if len(roleLines(source)) == 0 {
			t.Errorf("missed %s", source)
		}
	}
	if !reflect.DeepEqual(roleLines(`const name = "sample"`), map[string]int{}) {
		t.Fatal("unrelated source matched")
	}
	counts := roleLines("if m.Role == x {}\nif m.Role == x {}")
	for _, count := range counts {
		if count != 2 {
			t.Fatal("duplicate comparison not counted")
		}
	}
	if len(counts) != 1 {
		t.Fatal("comparison fingerprint changed")
	}
}
