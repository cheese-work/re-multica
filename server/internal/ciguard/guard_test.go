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
		"/usr/bin/gh run watch",
		"FOO=1 gh run watch 5",
		"timeout 600 gh pr checks 9 --watch",
		"sleep 20",
		"sleep 20s",
		"sleep 1m",
		"sleep 10 10",
		"sleep infinity",
		"cd repo && sleep 30",
		"while true; do gh pr checks 1; sleep 25; done",
		"bash -c 'sleep 60'",
		"echo start\nsleep 45",
	} {
		reason := CheckCommand(command, false)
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
		"gh run view 1 --log-failed",
		"sleep 5",
		"sleep 19",
		"sleep 0.5",
		"sleep $DELAY",
		"echo sleep 30",
		`git commit -m "sleep 30 fix"`,
		"npm run watch",
		"{not json or shell",
	} {
		if reason := CheckCommand(command, false); reason != "" {
			t.Errorf("CheckCommand(%q) denied: %s", command, reason)
		}
	}
}

func TestCheckCommandAllowsEmptySleepOperand(t *testing.T) {
	if reason := CheckCommand(`sleep ""`, false); reason != "" {
		t.Fatalf("empty operand denied: %s", reason)
	}
}

// A background sleep holds no turn open; a background watch still waits on CI.
func TestCheckCommandBackgroundAllowsOnlySleep(t *testing.T) {
	if reason := CheckCommand("sleep 30; echo BGDONE", true); reason != "" {
		t.Errorf("background sleep denied: %s", reason)
	}
	for _, command := range []string{"gh run watch 1", "gh pr checks 2 --watch"} {
		if CheckCommand(command, true) == "" {
			t.Errorf("background %q allowed", command)
		}
	}
}
