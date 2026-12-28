/bin/bash -lc ". ./box.sh && box python3 - <<'PY'
from pathlib import Path
cases=[('zero','for q in \"sample\" \"other\"; do echo \""'$q"; gh search prs "$q"; gh search issues "$q"; sleep 0; done'"',False),('zero_units','while false; do sleep 0s 0m 0h 0d; done',False),('quoted_zero','while false; do /bin/sleep \"0.0\"; done',False),('wrapped_zero',\"docker exec c sh -c 'while false; do sleep 0; done'\",False),('zero_redirect','while false; do sleep 0 >/dev/null; done',False),('nested_zero','for a in x; do for b in y; do sleep 0; done; done',False),('positive','while false; do sleep 0.1; done',True),('mixed','while false; do sleep 0; sleep 1; done',True),('multiple_operands','while false; do sleep 0 1; done',True),('unknown','while false; do sleep "'$DELAY; done'"',True),('wrapped_positive',\"docker exec c sh -c 'while false; do sleep 1; done'\",True)]
import json
for pkg,fn,call in [('ciguard','guard_zero_sleep_test.go','CheckCommand'),('daemon','wait_watchdog_zero_sleep_test.go','PollingCommand')]:
 p=Path('example/server/internal')/pkg/fn
 text=f'package {pkg}\\n\\nimport \"testing\"\\n\\n// RC-561: a zero-duration sleep does not wait between checks.\\nfunc Test{call}ZeroSleepLoop(t *testing.T) {{\\n\\tfor _, tt := range []struct {{\\n\\t\\tname, command string\\n\\t\\tdenied bool\\n\\t}}{{\\n'
 for name,cmd,denied in cases: text+=f'\\t\\t{{{json.dumps(name)}, {json.dumps(cmd)}, {str(denied).lower()}}},\\n'
 text+=f'\\t}} {{\\n\\t\\tt.Run(tt.name, func(t *testing.T) {{\\n\\t\\t\\tif reason := {call}(tt.command); (reason "'!= "") != tt.denied {{'"\\n\\t\\t\\t\\tt.Fatalf(\"{call}(%q) = %q, want denied=%v\", tt.command, reason, tt.denied)\\n\\t\\t\\t}}\\n\\t\\t}})\\n\\t}}\\n}}\\n'
 if pkg=='ciguard': text+='\\nfunc TestShellLoopSleepsZero(t *testing.T) {\\n\\tif ShellLoopSleeps(\"while false; do sleep 0; done\") {\\n\\t\\tt.Fatal(\"zero-duration sleep reported as polling\")\\n\\t}\\n}\\n'
 p.write_text(text)
PY
mkdir -p go-cache go-mod-cache
podman run --rm --network host -v \""'$PWD/example:/src" -v "$PWD/go-cache:/root/.cache/go-build" -v "$PWD/go-mod-cache:/go/pkg/mod" -w /src/server docker.io/library/golang:1.26.9 go test ./internal/ciguard ./internal/daemon -run "Test(CheckCommandZeroSleepLoop|PollingCommandZeroSleepLoop|ShellLoopSleepsZero)$" -count=1'