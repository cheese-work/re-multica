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

// RC-330: every runtime is refused poll loops and `watch`, not only CI waits,
// and the refusal says how to yield with a wakeup instead.
func TestCheckCommandDeniesPollLoopsAndWatch(t *testing.T) {
	for _, command := range []string{
		"while true; do gh pr checks 1; sleep 5; done",
		"until curl -sf http://127.0.0.1:8080/health; do sleep 2; done",
		"for i in $(seq 30); do kubectl get pods; sleep 10; done",
		"while ! podman ps\ndo\n  sleep 1\ndone",
		"bash -lc 'while true; do gh run view 1; sleep 3; done'",
		"/bin/bash -c 'until gh pr view 1; do sleep $DELAY; done'",
		"timeout 600 bash -c 'while true; do curl -s x; sleep 3; done'",
		"eval 'until test -f done.txt; do sleep 1; done'",
		"watch -n 5 gh pr checks 1",
		"/usr/bin/watch kubectl get pods",
	} {
		// A poll loop or watch run in the background still polls.
		if CheckCommand(command, true) == "" {
			t.Errorf("background CheckCommand(%q) allowed a poll", command)
		}
		reason := CheckCommand(command, false)
		if reason == "" {
			t.Errorf("CheckCommand(%q) allowed a poll", command)
			continue
		}
		for _, want := range []string{"multica issue wakeup create", "--until-pr", "--until-children-done", "--after", "multica chat wakeup create", "end the turn"} {
			if !strings.Contains(reason, want) {
				t.Errorf("CheckCommand(%q) reason lacks %q: %s", command, want, reason)
			}
		}
	}
}

func TestCheckCommandAllowsLoopsThatDoNotSleep(t *testing.T) {
	for _, command := range []string{
		"for f in a.go b.go; do gofmt -l $f; done",
		"while read line; do echo $line; done < list.txt",
		"for i in 1 2; do echo $i; done; sleep 5",
		`echo "while true; do sleep 5; done"`,
		"npm run watch",
		"gh pr checks 7",
	} {
		if reason := CheckCommand(command, false); reason != "" {
			t.Errorf("CheckCommand(%q) denied: %s", command, reason)
		}
	}
}

func TestCheckArgsReadsOneCommandWithoutShellSplitting(t *testing.T) {
	for _, argv := range [][]string{{"sleep", "30"}, {"watch", "date"}, {"gh", "run", "watch", "1"}, {"gh", "pr", "checks", "1", "--watch"}} {
		if CheckArgs(argv) == "" {
			t.Errorf("CheckArgs(%q) allowed a wait", argv)
		}
	}
	for _, argv := range [][]string{{"sleep", "5"}, {"gh", "pr", "create", "--title", "fix; sleep 30"}, {"gh", "pr", "checks", "1"}, nil} {
		if reason := CheckArgs(argv); reason != "" {
			t.Errorf("CheckArgs(%q) denied: %s", argv, reason)
		}
	}
}

// RC-330: a timeout of a minute or more around a wait only bounds how long the
// run holds its slot; it is refused like the wait itself.
func TestCheckCommandDeniesLongTimeoutWaits(t *testing.T) {
	for _, command := range []string{
		"timeout 600 kubectl wait --for=condition=ready pod/web",
		"timeout 5m kubectl rollout status deploy/web",
		"timeout 120 bash -c 'until curl -sf http://127.0.0.1/health; do :; done'",
		"timeout 300 tail -f deploy.log",
		"timeout -k 5 900 docker wait web",
		"timeout 90 sleep 10",
		"timeout 1h podman wait --condition=healthy db",
		"timeout 60 gh run view 1 --exit-status --wait",
	} {
		reason := CheckCommand(command, false)
		if reason == "" {
			t.Errorf("CheckCommand(%q) allowed a long timeout wait", command)
			continue
		}
		for _, want := range []string{"multica issue wakeup create", "--until-pr", "--until-children-done", "--after", "multica chat wakeup create"} {
			if !strings.Contains(reason, want) {
				t.Errorf("CheckCommand(%q) reason lacks %q: %s", command, want, reason)
			}
		}
	}
	for _, command := range []string{
		"timeout 600 go test ./...",
		"timeout 900 make build",
		"timeout 30 kubectl wait --for=condition=ready pod/web",
		"timeout 59 sleep 10",
		"timeout 120 bash -c 'for f in a b; do gofmt -l $f; done'",
	} {
		if reason := CheckCommand(command, false); reason != "" {
			t.Errorf("CheckCommand(%q) denied: %s", command, reason)
		}
	}
}

func TestCheckArgsDeniesLongTimeoutWaits(t *testing.T) {
	for _, argv := range [][]string{
		{"timeout", "600", "kubectl", "wait", "pod/web"},
		{"timeout", "600", "bash", "-c", "while true; do curl -s x; done"},
	} {
		if CheckArgs(argv) == "" {
			t.Errorf("CheckArgs(%q) allowed a long timeout wait", argv)
		}
	}
	if reason := CheckArgs([]string{"timeout", "600", "go", "test", "./..."}); reason != "" {
		t.Errorf("timeout around a build denied: %s", reason)
	}
}

func TestCheckCommandToleratesBareLoopsAndTimeouts(t *testing.T) {
	for _, command := range []string{"timeout 120 bash -c 'for'", "timeout -k", "timeout 600", "while", "timeout -k 5"} {
		_ = CheckCommand(command, false)
		_ = CheckArgs(strings.Fields(command))
	}
}
