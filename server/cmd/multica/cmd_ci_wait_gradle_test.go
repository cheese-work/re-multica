package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestCIWaitHookGradleProperties(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GRADLE_USER_HOME", filepath.Join(home, "custom gradle"))
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	path := filepath.Join(home, ".gradle", "gradle.properties")
	project, _, _ := secretRepo(t)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const fixture = "synthetic-orbit-88443"
	if err := os.WriteFile(path, []byte("repositoryPassword="+fixture+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, tool string
		input      map[string]any
		deny       bool
	}{
		{"cat", "Bash", map[string]any{"command": "cat " + path}, true},
		{"grep", "Bash", map[string]any{"command": "grep repository ~/.gradle/gradle.properties"}, true},
		{"recursive grep", "Bash", map[string]any{"command": "grep -r repository ~/.gradle"}, true},
		{"recursive grep parent", "Bash", map[string]any{"command": "grep -R repository ~"}, true},
		{"properties glob", "Bash", map[string]any{"command": "cat ~/.gradle/*.properties"}, true},
		{"read after cd home", "Bash", map[string]any{"command": "cd ~ && cat .gradle/gradle.properties", "workdir": project}, true},
		{"grep then fail", "Bash", map[string]any{"command": "grep repository ~/.gradle/gradle.properties; false"}, true},
		{"home expansion", "Bash", map[string]any{"command": `cat "${HOME}/.gradle/gradle.properties"`}, true},
		{"custom home", "Bash", map[string]any{"command": `cat "$GRADLE_USER_HOME/gradle.properties"`}, true},
		{"custom home absolute", "Bash", map[string]any{"command": `cat "` + filepath.Join(home, "custom gradle", "gradle.properties") + `"`}, true},
		{"cd to custom home", "Bash", map[string]any{"command": `cd "$GRADLE_USER_HOME" && cat gradle.properties`}, true},
		{"custom home count", "Bash", map[string]any{"command": `grep -c repository "` + filepath.Join(home, "custom gradle", "gradle.properties") + `"`}, false},
		{"workdir", "Bash", map[string]any{"command": "cat gradle.properties", "workdir": filepath.Dir(path)}, true},
		{"cd", "Bash", map[string]any{"command": "cd ~/.gradle && cat gradle.properties"}, true},
		{"recursive grep in gradle home", "Bash", map[string]any{"command": "cd ~/.gradle && grep -r repository"}, true},
		{"recursive grep in home", "Bash", map[string]any{"command": "cd ~ && grep -r repository"}, true},
		{"rg in gradle home", "Bash", map[string]any{"command": "rg repository", "workdir": filepath.Dir(path)}, true},
		{"recursive grep with flag value", "Bash", map[string]any{"command": "cd ~/.gradle && grep -r -A 3 repository"}, true},
		{"recursive grep with redirect", "Bash", map[string]any{"command": "cd ~/.gradle && grep -r repository 2>/dev/null"}, true},
		{"nested shell", "Bash", map[string]any{"command": "bash -lc 'cd ~/.gradle && grep -r repository'"}, true},
		{"joined quoting", "Bash", map[string]any{"command": `cat "$HOME"/.gradle/gradle.properties`}, true},
		{"split quoting", "Bash", map[string]any{"command": `cat ~/.gr'adle'/"gradle".properties`}, true},
		{"joined quoting after redirect", "Bash", map[string]any{"command": `cat < "${HOME}"/.gradle/gradle.properties`}, true},
		{"pushd", "Bash", map[string]any{"command": "pushd ~/.gradle && cat gradle.properties"}, true},
		{"cd with option", "Bash", map[string]any{"command": "cd -P ~/.gradle && cat gradle.properties"}, true},
		{"cd with redirect", "Bash", map[string]any{"command": "cd ~/.gradle 2>/dev/null && cat gradle.properties"}, true},
		{"count with joined quoting", "Bash", map[string]any{"command": `grep -c repository "$HOME"/.gradle/gradle.properties`}, false},
		{"recursive grep in project", "Bash", map[string]any{"command": "cd " + project + " && grep -r repository"}, false},
		{"recursive grep of existing dir", "Bash", map[string]any{"command": "cd ~ && grep -r repository " + project}, false},
		{"count", "Bash", map[string]any{"command": `grep -c '^repositoryPassword=' "$HOME/.gradle/gradle.properties"`}, false},
		{"count with fallback", "Bash", map[string]any{"command": "grep -c repository " + path + " || true"}, false},
		{"quoted commit message", "Bash", map[string]any{"command": "git commit -m 'Document " + path + "'", "workdir": project}, false},
		{"unrelated recursive grep", "Bash", map[string]any{"command": "grep -r repository " + project}, false},
		{"count with second command", "Bash", map[string]any{"command": "grep -c repository " + path + "; cat " + path}, true},
		{"count with wrong option", "Bash", map[string]any{"command": "grep -c -l repository " + path}, true},
		{"build", "Bash", map[string]any{"command": "./gradlew --gradle-user-home ~/.gradle assembleDebug"}, false},
		{"project properties", "Bash", map[string]any{"command": "cat gradle.properties"}, false},
		{"native Read", "Read", map[string]any{"file_path": path}, true},
		{"native Grep", "Grep", map[string]any{"path": path, "output_mode": "content"}, true},
		{"native Grep glob", "Grep", map[string]any{"path": filepath.Dir(path), "glob": "gradle.properties", "output_mode": "content"}, true},
		{"native Grep parent", "Grep", map[string]any{"path": home, "output_mode": "content"}, true},
		{"unrelated native Grep", "Grep", map[string]any{"path": project, "output_mode": "content"}, false},
		{"native Grep count", "Grep", map[string]any{"path": path, "pattern": "^repositoryPassword=", "output_mode": "count"}, false},
		{"unrelated native Read", "Read", map[string]any{"file_path": filepath.Join(home, "project", "gradle.properties")}, false},
		{"OpenCode bash", "bash", map[string]any{"command": "cat gradle.properties", "workdir": filepath.Dir(path)}, true},
		{"OpenCode read", "read", map[string]any{"filePath": path}, true},
		{"OpenCode grep", "grep", map[string]any{"path": filepath.Dir(path), "pattern": "repository"}, true},
		{"Muse read", "read_file", map[string]any{"path": path}, true},
		{"Muse search", "search", map[string]any{"paths": []string{project, filepath.Dir(path)}, "pattern": "repository"}, true},
		{"Muse count", "bash", map[string]any{"command": "grep -c repository " + path}, false},
		{"Muse monitor", "monitor", map[string]any{"command": "cat " + path}, true},
		{"Muse monitor count", "monitor", map[string]any{"command": "grep -c repository " + path}, false},
		{"Muse bash input", "bash_input", map[string]any{"chars": "cat " + path + "\n"}, true},
		{"Muse bash input count", "bash_input", map[string]any{"chars": "grep -c repository " + path + "\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(map[string]any{"cwd": home, "tool_name": tc.tool, "tool_input": tc.input})
			if err != nil {
				t.Fatal(err)
			}
			out := runCIWaitHook(t, string(data))
			if tc.deny {
				if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "gradle.properties") || strings.Contains(out, fixture) {
					t.Fatal("expected a denial mentioning gradle.properties without its contents")
				}
			} else if out != "" {
				t.Fatalf("expected the tool call to run, got %q", out)
			}
		})
	}
	if raw := runCIWaitHook(t, bashHookInput("cat "+path)); !strings.Contains(raw, `"permissionDecision":"deny"`) {
		t.Fatal("expected the hook to deny the direct read")
	}
	sh := exec.Command("grep", "-c", "^repositoryPassword=", path)
	if out, err := sh.Output(); err != nil || string(out) != "1\n" {
		t.Fatal("expected a numeric count without the fixture credential")
	}
	t.Setenv(cli.TaskConfigRootEnv, "")
	if out := runCIWaitHook(t, bashHookInput("cat "+path)); out != "" {
		t.Fatal("expected the hook to leave interactive sessions alone")
	}
}
