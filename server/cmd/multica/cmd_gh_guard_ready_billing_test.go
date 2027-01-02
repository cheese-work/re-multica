package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestGHReadyBillingWaiver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("system billing policy is disabled on Windows")
	}
	const callerPolicyEnv = "MULTICA_GH_READY_BILLING_CONFIG"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const branch = "RC-1490/test"
	const verdict = "ReviewMan (Claude) reviewed " + head + ": PASS\nBase: " + base +
		"\nReviewer: ReviewMan (Anthropic) · Author: DevPool (OpenAI)"
	const billingRepo = "example/widgets"
	const checkName = "widget validation"
	const workflow = ".github/workflows/widgets.yml"
	const manifest = "widget-links.tsv"
	const policy = `{"repository":"` + billingRepo + `","base_sha":"` + base + `","manifest":"` + manifest + `","jobs":{
		"` + checkName + `":{"workflow":"` + workflow + `","inputs":["` + manifest + `","tools/check-format.py","tools/format.py","hooks","tools/run-hook.sh","tools/check-source.py"]}
	}}`
	const jobs = `{"total_count":1,"jobs":[{"id":12,"name":"` + checkName + `","run_id":42,"run_attempt":2,"head_sha":"` + head +
		`","status":"completed","conclusion":"failure","steps":[],"runner_id":0,"runner_name":""}]}`
	const diff = `{"files":[{"filename":"SETUP.md"}]}`
	const pr = `"number":7,"state":"OPEN","isDraft":true,"headRefOid":"` + head + `","baseRefOid":"` + base +
		`","headRefName":"` + branch + `","baseRefName":"main","mergeable":"MERGEABLE",
		"labels":{"pageInfo":{"hasNextPage":false},"nodes":[]},
		"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[{"isResolved":true}]},
		"comments":{"nodes":[{"author":{"login":"re-cheese-dev","__typename":"Bot"},"body":` + `%s` + `,"createdAt":"2026-12-29T00:00:00Z"}]},
		"timelineItems":{"nodes":[]},
		"commits":{"pageInfo":{"hasNextPage":false},"nodes":[{"commit":{"author":{"name":"DevPool (Multica)"}}}]},
		"head":{"nodes":[{"commit":{"oid":"` + head + `","statusCheckRollup":{"state":"FAILURE"}}}]}`
	const billing = `,"changedFiles":1,"bases":{"nodes":[]},"billing":{"nodes":[{"commit":{"oid":"` + head + `",
		"checkSuites":{"totalCount":1,"nodes":[{"status":"COMPLETED","branch":{"name":"` + branch + `"},
			"matchingPullRequests":{"nodes":[{"number":7,"baseRefName":"main"}]},
			"workflowRun":{"databaseId":42,"event":"pull_request","runAttempt":2,"file":{"path":"` + workflow + `"}}}]},
		"statusCheckRollup":{"contexts":{"totalCount":2,"nodes":[
			{"__typename":"CheckRun","name":"test","status":"COMPLETED","conclusion":"SUCCESS"},
			{"__typename":"CheckRun","databaseId":12,"name":"` + checkName + `","status":"COMPLETED","conclusion":"FAILURE",
			 "steps":{"totalCount":0},"annotations":{"totalCount":1,"nodes":[
				{"path":".github","annotationLevel":"FAILURE","message":%s}]},
			 "checkSuite":{"commit":{"oid":"` + head + `"},"app":{"slug":"github-actions"},"workflowRun":{"databaseId":42}}}
		]}}}}]}`
	repo := func(name, fields, extra string) string {
		return `{"data":{"repository":{"nameWithOwner":"` + name + `",` + extra + `"pullRequest":{` + fields + `}}}}`
	}
	quotedVerdict, _ := json.Marshal(verdict)
	fields := fmt.Sprintf(pr, quotedVerdict)
	note, _ := json.Marshal(readyBillingMessage)
	evidence := repo(billingRepo, fields+fmt.Sprintf(billing, note),
		`"main":{"target":{"oid":"`+base+`"}},"manifest":{"text":"target\tlinked/file\n","isTruncated":false},
		 "sameBranch":{"totalCount":1,"nodes":[{"number":7}]},`)
	for _, tc := range []struct {
		name, source, old, new string
		wantReady              bool
		wantCalls              []string
	}{
		{name: "billing refusal", wantReady: true, wantCalls: []string{"ready", "billing", "jobs", "diff", "billing"}},
		{name: "caller policy ignored when system policy is absent", source: "missing-file", wantCalls: []string{"ready"}},
		{name: "writable system policy rejected", source: "writable", wantCalls: []string{"ready"}},
		{name: "symlinked system policy rejected", source: "symlink", wantCalls: []string{"ready"}},
		{name: "config cannot be read as a file", source: "directory", wantCalls: []string{"ready"}},
		{name: "invalid JSON", source: "config", old: policy, new: "{", wantCalls: []string{"ready"}},
		{name: "stale config", source: "config", old: base, new: head, wantCalls: []string{"ready"}},
		{name: "invalid input path", source: "config", old: "tools/format.py", new: "tools/*.py", wantCalls: []string{"ready"}},
		{name: "empty input list", source: "config", old: `["widget-links.tsv","tools/check-format.py","tools/format.py","hooks","tools/run-hook.sh","tools/check-source.py"]`, new: "[]", wantCalls: []string{"ready"}},
		{name: "all green", source: "ready", old: "FAILURE", new: "SUCCESS", wantReady: true, wantCalls: []string{"ready"}},
		{name: "pending", source: "ready", old: "FAILURE", new: "PENDING", wantCalls: []string{"ready"}},
		{name: "no independent pass", source: "ready", old: ": PASS", new: ": CHANGES NEEDED", wantCalls: []string{"ready"}},
		{name: "unlisted repo", source: "repo", new: "acme/app", wantCalls: []string{"ready"}},
		{name: "different PR", source: "billing", old: `"number":7,"baseRefName":"main"`, new: `"number":8,"baseRefName":"main"`},
		{name: "branch reused", source: "billing", old: `"sameBranch":{"totalCount":1`, new: `"sameBranch":{"totalCount":2`},
		{name: "base retargeted", source: "billing", old: `"bases":{"nodes":[]}`, new: `"bases":{"nodes":[{}]}`},
		{name: "unlisted job", source: "billing", old: checkName, new: "other"},
		{name: "no other success", source: "billing", old: `"conclusion":"SUCCESS"`, new: `"conclusion":"SKIPPED"`},
		{name: "unrelated failure", source: "billing", old: string(note), new: `"The job timed out."`},
		{name: "non-actions check", source: "billing", old: "github-actions", new: "other-app"},
		{name: "incomplete checks", source: "billing", old: `"contexts":{"totalCount":2`, new: `"contexts":{"totalCount":3`},
		{name: "reported step", source: "billing", old: `"steps":{"totalCount":0}`, new: `"steps":{"totalCount":1}`},
		{name: "runner assigned", source: "jobs", old: `"runner_id":0`, new: `"runner_id":9`},
		{name: "missing runner data", source: "jobs", old: `"runner_id":0`, new: `"runner_id":null`},
		{name: "other attempt", source: "jobs", old: `"run_attempt":2`, new: `"run_attempt":1`},
		{name: "workflow changed", source: "diff", old: "SETUP.md", new: workflow},
		{name: "format test changed", source: "diff", old: "SETUP.md", new: "tools/check-format.py"},
		{name: "formatter changed", source: "diff", old: "SETUP.md", new: "tools/format.py"},
		{name: "hook directory changed", source: "diff", old: "SETUP.md", new: "Hooks/pre-commit"},
		{name: "hook launcher changed", source: "diff", old: "SETUP.md", new: "tools/run-hook.sh"},
		{name: "hook dependency changed", source: "diff", old: "SETUP.md", new: "tools/check-source.py"},
		{name: "invalid manifest path", source: "billing", old: "linked/file", new: "linked/*"},
		{name: "manifest source renamed", source: "diff", old: `"filename":"SETUP.md"`, new: `"filename":"SETUP.md","previous_filename":"Linked/File"`},
		{name: "diff truncated", source: "diff", old: `[{"filename":"SETUP.md"}]`, new: "[]"},
		{name: "new hold on final read", source: "final", old: `"hasNextPage":false},"nodes":[]`, new: `"hasNextPage":false},"nodes":[{"name":"hold"}]`},
		{name: "new run on final read", source: "final", old: `"runAttempt":2`, new: `"runAttempt":3`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := billingRepo
			if tc.source == "repo" {
				name = tc.new
			}
			dir := t.TempDir()
			configPath := filepath.Join(dir, "billing.json")
			switch tc.source {
			case "directory":
				configPath = dir
			case "missing-file":
			default:
				body := policy
				if tc.source == "config" {
					body = strings.Replace(body, tc.old, tc.new, 1)
					if body == policy {
						t.Fatal("config fixture was not changed")
					}
				}
				fixture := configPath
				if tc.source == "symlink" {
					fixture = filepath.Join(dir, "target.json")
					if err := os.Symlink(fixture, configPath); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(fixture, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if tc.source == "writable" {
					if err := os.Chmod(fixture, 0660); err != nil {
						t.Fatal(err)
					}
				}
			}
			var calls []string
			billingReads := 0
			read := func(args []string) ([]byte, error) {
				var source, body string
				switch {
				case slices.Contains(args, "query="+readyQuery):
					source, body = "ready", repo(name, fields, "")
				case slices.Contains(args, "query="+readyBillingQuery):
					if !slices.Contains(args, "manifest="+base+":"+manifest) ||
						!slices.Contains(args, "owner=example") || !slices.Contains(args, "name=widgets") {
						t.Fatalf("unexpected billing query arguments: %q", args)
					}
					source, body = "billing", evidence
					billingReads++
				case slices.Contains(args, "repos/"+billingRepo+"/actions/runs/42/jobs?filter=latest&per_page=100"):
					source, body = "jobs", jobs
				case slices.Contains(args, "repos/"+billingRepo+"/compare/"+base+"..."+head):
					source, body = "diff", diff
				default:
					t.Fatalf("unexpected GitHub read: %q", args)
				}
				calls = append(calls, source)
				if source == tc.source || tc.source == "final" && source == "billing" && billingReads == 2 {
					if !strings.Contains(body, tc.old) {
						t.Fatalf("fixture does not contain %q", tc.old)
					}
					body = strings.Replace(body, tc.old, tc.new, 1)
				}
				return []byte(body), nil
			}
			loadPolicy := func(path, repo, base string) *readyBillingPolicy {
				if path != readyBillingPolicyPath {
					t.Errorf("policy lookup used %q, want %q", path, readyBillingPolicyPath)
					return nil
				}
				return readReadyBillingPolicy(configPath, repo, base)
			}
			env := map[string]string{}
			for _, key := range execenv.CodexShellEnvAllowlist([]string{callerPolicyEnv + "=" + configPath}, nil, nil) {
				env[key] = configPath
			}
			if tc.source == "missing-file" {
				callerPath := filepath.Join(dir, "caller.json")
				if err := os.WriteFile(callerPath, []byte(policy), 0600); err != nil {
					t.Fatal(err)
				}
				env[callerPolicyEnv] = callerPath
			}
			err := checkGHReadyWithPolicy([]string{"pr", "ready", "7", "-R", name}, mapEnv(env), read, loadPolicy)
			if (err == nil) != tc.wantReady || err != nil && !strings.Contains(err.Error(), "green CI") {
				t.Fatalf("readiness = %v, want ready %v (reads %v)", err, tc.wantReady, calls)
			}
			if tc.wantCalls != nil && !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("reads = %v, want %v", calls, tc.wantCalls)
			}
		})
	}
}
