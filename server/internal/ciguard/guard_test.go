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
		for _, want := range []string{"multica issue wakeup create <issue> --until-pr checks --expires-in 1h --on-timeout wake --instruction 'Report the PR check result or the timeout'", "started by hand on the PR head", "anything but PR checks", "gh pr checks <pr>"} {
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

// RC-330: every runtime is refused poll loops and `watch`, not only CI waits,
// and the refusal says how to yield with a wakeup instead.
func TestCheckCommandDeniesPollLoopsAndWatch(t *testing.T) {
	for _, command := range []string{
		"bash <<'EOF'\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash -s <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"timeout 600 bash <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat <<EOF | bash\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash 2>&1 <<'EOF'\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash \\\n -s <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash &>log <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat <<EOF |& bash\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat <<EOF \\\n| bash\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cd x && sh <<-EOF\n\twhile true; do gh pr checks 1; sleep 5; done\nEOF",
		// A comment does not continue its line.
		"bash <<EOF # run it \\\nwhile true\ndo sleep 5\ndone\nEOF",
		"bash -o pipefail -c 'while true; do gh pr checks 1; sleep 5; done'",
		"docker exec c sh -c 'while true; do gh pr checks 1; sleep 5; done'",
		"ssh h 'while true; do gh pr checks 1; sleep 5; done'",
		"sh -c $'while true; do gh pr checks 1; sleep 5; done'",
		"bash -c 'bash -c \"while true; do gh pr checks 1; sleep 5; done\"'",
		"sh -c $'while true\\ndo sleep 5\\ndone'",
		"bash <<EOF\nsleep 300\nEOF",
		"echo $((x<<y))\nsleep 60",
		"echo \"$(date) <<EOF\"\nsleep 60",
		"cat <<'END OF'\nx\nEND OF\nsleep 60",
		"while true; do gh pr checks 1; sleep 5; done",
		"until curl -sf http://127.0.0.1:8080/health; do sleep 2; done",
		"for i in $(seq 30); do kubectl get pods; sleep 10; done",
		"while ! podman ps\ndo\n  sleep 1\ndone",
		"bash -lc 'while true; do gh run view 1; sleep 3; done'",
		"/bin/bash -c 'until gh pr view 1; do sleep $DELAY; done'",
		"timeout 600 bash -c 'while true; do curl -s x; sleep 3; done'",
		"eval 'until test -f done.txt; do sleep 1; done'",
		// A shell's /proc cmdline drops the quotes: the loop goes on past its script.
		"/bin/bash -c while true; do gh pr checks 1; sleep 5; done",
		"bash -lc until curl -sf x; do sleep 2; done",
		"watch -n 5 gh pr checks 1",
		"/usr/bin/watch kubectl get pods",
	} {
		reason := CheckCommand(command)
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
		"cat <<EOF # note \\\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat 2>&1 <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat \\\n <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash x.sh\ncat <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"echo bash \\\\\ncat <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
	} {
		if reason := CheckCommand(command); reason != "" {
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
		reason := CheckCommand(command)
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
		if reason := CheckCommand(command); reason != "" {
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
		_ = CheckCommand(command)
		_ = CheckArgs(strings.Fields(command))
	}
}

// RC-561: comments are not commands, and do not open a quote or a heredoc.
func TestCheckCommandIgnoresComments(t *testing.T) {
	for _, command := range []string{
		"cat > a.sh <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"for f in a; do echo $f; done; sleep 2",
		"echo \"do it\"; sleep 2",
		"echo ok # then; sleep 30",
		"# while true; do sleep 1; done\ntrue",
		"true # a; gh run watch 9",
		"git commit -m \"$(cat <<'EOF'\nfix: x\n\nsleep 60\nEOF\n)\"",
	} {
		if reason := CheckCommand(command); reason != "" {
			t.Errorf("CheckCommand(%q) denied: %s", command, reason)
		}
	}
	for _, command := range []string{
		"# don't wait\nsleep 30",
		"# see <<EOF\nsleep 30",
		"echo \"$((1<<4))\"\nsleep 30",
		`echo \# x; sleep 30`,
		"echo ${#list} $# a#b; sleep 30",
		"eval 'true\n# why\nwhile true; do sleep 1; done' < /dev/null",
		"bash -c 'true;\n# why\nsleep 30'",
	} {
		if CheckCommand(command) == "" {
			t.Errorf("CheckCommand(%q) allowed a wait", command)
		}
	}
}
