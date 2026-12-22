package ciguard

import (
	"strings"
	"testing"
)

func TestCheckCommandDeniesCIWaits(t *testing.T) {
	for _, command := range []string{
		"gh run watch 123",
		"gh pr checks 7 --watch",
		"gh pr checks --watch --interval 10 7",
		"gh -R cheese-work/re-multica pr checks 66 --watch",
		"gh pr checks 66 --repo owner/repo --watch",
		"gh --repo owner/repo run watch 9",
		"/usr/bin/gh run watch",
		"FOO=1 gh run watch 5",
		"timeout 600 gh pr checks 9 --watch",
		"sleep 20",
		"sleep 20s",
		"sleep 1m",
		"sleep 10 10",
		"sleep infinity",
		"sleep 30; echo BGDONE",
		"cd repo && sleep 30",
		"while true; do gh pr checks 1; sleep 25; done",
		"bash -c 'sleep 60'",
		"bash -c 'cd repo; sleep 60'",
		"echo start\nsleep 45",
		`echo "done" ; sleep 30`,
		"cat <<EOF > notes.txt\nhello\nEOF\nsleep 40",
	} {
		reason := CheckCommand(command)
		if reason == "" {
			t.Errorf("CheckCommand(%q) allowed a CI wait", command)
			continue
		}
		for _, want := range []string{"multica issue wakeup create", "--until-pr", "gh pr checks <pr>"} {
			if !strings.Contains(reason, want) {
				t.Errorf("CheckCommand(%q) reason lacks %q: %s", command, want, reason)
			}
		}
	}
}

func TestCheckCommandAllowsOtherCommands(t *testing.T) {
	for _, command := range []string{
		"",
		"gh pr checks 7",
		"gh -R cheese-work/re-multica pr checks 66",
		"gh run view 1 --log-failed",
		"sleep 5",
		"sleep 19",
		"sleep 0.5",
		"sleep $DELAY",
		`sleep ""`,
		"echo sleep 30",
		`git commit -m "sleep 30 fix"`,
		"echo 'example; gh run watch 42'",
		`git commit -m "wait; sleep 30"`,
		"cat <<EOF > notes.md\ngh run watch 42\nsleep 60\nEOF",
		"cat <<'EOF'\ngh pr checks 1 --watch\nEOF\necho ok",
		"npm run watch",
		"{not json or shell",
	} {
		if reason := CheckCommand(command); reason != "" {
			t.Errorf("CheckCommand(%q) denied: %s", command, reason)
		}
	}
}
