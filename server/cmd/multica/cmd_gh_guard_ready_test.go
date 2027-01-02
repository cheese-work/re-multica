package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGHGuardRequiresDraftOnCreate(t *testing.T) {
	newProductRepo(t, t.TempDir())
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"implicit ready", []string{"pr", "create"}, "draft"},
		{"explicit ready", []string{"pr", "new", "--draft=false"}, "draft"},
		{"draft", []string{"pr", "create", "-d"}, ""},
		{"undo", []string{"pr", "ready", "7", "--undo", "-R", "acme/app"}, ""},
		{"GraphQL ready", []string{"api", "graphql", "-f", "query=mutation { markPullRequestReadyForReview(input:{pullRequestId:\"id\"}) { clientMutationId } }"}, "pr ready"},
		{"REST ready", []string{"api", "repos/acme/app/pulls/7/ready_for_review", "-XPOST"}, "pr ready"},
		{"GraphQL opaque", []string{"api", "graphql", "--input", "-"}, "inline"},
		{"GraphQL read", []string{"api", "graphql", "-f", "query=query { viewer { login } }"}, ""},
		{"REST create", []string{"api", "repos/acme/app/pulls", "-XPOST"}, "draft"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkGHRules(tc.args, mapEnv(nil))
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGHGuardChecksReadyBeforeMutation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh")
	}
	dir := t.TempDir()
	writeGHFixture(t, filepath.Join(dir, "gh"), `#!/bin/sh
case "$1" in
api) echo read >> "$GH_CALLS"; printf '%s' "$GH_READY_RESPONSE" ;;
pr) echo mutate >> "$GH_CALLS" ;;
*) exit 2 ;;
esac
`)
	const head = "cccccccccccccccccccccccccccccccccccccccc"
	const base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const pass = `{"author":{"login":"re-cheese-dev","__typename":"Bot"},"createdAt":"2026-12-29T00:00:00Z","body":"ReviewMan (Claude) reviewed ` + head + `: PASS\nBase: ` + base + ` · Reviewer: ReviewMan (Anthropic, claude-sonnet-5-6) · Author: DevPool (OpenAI, Codex GPT-6)"}`
	const fixture = `{"data":{"repository":{"nameWithOwner":"acme/app","pullRequest":{
		"number":7,"state":"OPEN","isDraft":true,"headRefOid":"` + head + `","baseRefOid":"` + base + `","headRefName":"fix/example","baseRefName":"main","mergeable":"MERGEABLE",
		"labels":{"pageInfo":{"hasNextPage":false},"nodes":[]},
		"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[{"isResolved":true}]},
		"comments":{"nodes":[` + pass + `]},"timelineItems":{"nodes":[]},
		"commits":{"pageInfo":{"hasNextPage":false},"nodes":[{"commit":{"author":{"name":"DevPool (Multica)"}}}]},
		"head":{"nodes":[{"commit":{"oid":"` + head + `","statusCheckRollup":{"state":"SUCCESS"}}}]}
	}}}}`
	changes := func(sha string) string {
		return pass + "," + strings.Replace(pass, "reviewed "+head+": PASS", "reviewed "+sha+": CHANGES NEEDED", 1)
	}
	for _, tc := range []struct {
		name, before, after, wantErr, wantCalls string
		args                                    []string
	}{
		{name: "eligible app verdict", wantCalls: "read\nmutate\n"},
		{name: "lab before model without comma from PR 474", before: "OpenAI, Codex", after: "OpenAI Codex", wantCalls: "read\nmutate\n"},
		{name: "lab after model from PR 454", before: "Anthropic, claude-sonnet-5-6", after: "claude-sonnet-5-6, Anthropic", wantCalls: "read\nmutate\n"},
		{name: "base with merge-base note from PR 468", before: "Base: " + base, after: "Base: " + base + " (merge-base 3bcf8e8bad)", wantCalls: "read\nmutate\n"},
		{name: "same lab clean session", before: "DevPool (OpenAI, Codex GPT-6)", after: "DevPool (Anthropic)\\n\\nSame lab, clean session: another lab is unavailable.", wantCalls: "read\nmutate\n"},
		{name: "same lab marker in verdict metadata", before: pass, after: strings.NewReplacer("DevPool (OpenAI, Codex GPT-6)", "DevPool (Anthropic)", "Base: "+base, "Base: "+base+" · Fork class: fix · same lab, clean session").Replace(pass), wantCalls: "read\nmutate\n"},
		{name: "mention of clean session is not a marker", before: "DevPool (OpenAI, Codex GPT-6)", after: "DevPool (Anthropic)\\nThis review needs a same lab, clean session.", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "alternate reviewer for ReviewMan work", before: fixture, after: strings.NewReplacer("ReviewMan (Claude)", "DevPool (Codex)", "Reviewer: ReviewMan (Anthropic, claude-sonnet-5-6) · Author: DevPool (OpenAI, Codex GPT-6)", "Reviewer: DevPool (OpenAI) · Author: ReviewMan (Anthropic)", "DevPool (Multica)", "ReviewMan (Multica)").Replace(fixture), wantCalls: "read\nmutate\n"},
		{name: "base has extra SHA characters", before: "Base: " + base, after: "Base: " + base + "f", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "different reviewer lab than runtime", before: "ReviewMan (Anthropic,", after: "ReviewMan (Google,", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "ambiguous author lab", before: "DevPool (OpenAI, Codex GPT-6)", after: "DevPool (OpenAI, Anthropic)", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "eligible owner verdict", before: `"login":"re-cheese-dev","__typename":"Bot"`, after: `"login":"congvc-dev","__typename":"User"`, wantCalls: "read\nmutate\n"},
		{name: "no verdict", before: pass, wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "different head", before: "reviewed " + head, after: "reviewed " + base, wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "different base", before: "Base: " + base, after: "Base: " + head, wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "no base", before: "Base: " + base + " · ", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "same lab", before: "DevPool (OpenAI", after: "DevPool (Anthropic", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "unreviewed author", before: "DevPool (Multica)", after: "Other (Multica)", wantErr: "author named in the PASS", wantCalls: "read\n"},
		{name: "unknown signer", before: "re-cheese-dev", after: "unknown-bot", wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "superseded", before: pass, after: pass + "," + strings.Replace(pass, ": PASS", ": CHANGES NEEDED", 1), wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "superseded by annotated changes", before: pass, after: pass + "," + strings.Replace(pass, ": PASS", ": CHANGES NEEDED (P1)", 1), wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "superseded by another trusted verdict", before: pass, after: pass + "," + strings.Replace(pass, "ReviewMan (Claude) reviewed "+head+": PASS", "DevPool (Codex) reviewed "+head+": CHANGES NEEDED", 1), wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "superseded by changes with short head", before: pass, after: changes(head[:8]), wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "superseded by changes with backticked head", before: pass, after: changes("`" + head + "`"), wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "superseded by changes with backticked short head", before: pass, after: changes("`" + head[:8] + "`"), wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "changes with unrelated short head", before: pass, after: changes(base[:8]), wantCalls: "read\nmutate\n"},
		{name: "short head cannot grant PASS", before: "reviewed " + head, after: "reviewed " + head[:8], wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "changes on another head", before: pass, after: pass + "," + strings.Replace(pass, "reviewed "+head+": PASS", "reviewed "+base+": CHANGES NEEDED", 1), wantCalls: "read\nmutate\n"},
		{name: "redrafted", before: `"timelineItems":{"nodes":[]}`, after: `"timelineItems":{"nodes":[{"createdAt":"2026-12-29T00:01:00Z"}]}`, wantErr: "cross-lab PASS", wantCalls: "read\n"},
		{name: "pending CI", before: "SUCCESS", after: "PENDING", wantErr: "green CI", wantCalls: "read\n"},
		{name: "unknown mergeability", before: "MERGEABLE", after: "UNKNOWN", wantErr: "conflict-free", wantCalls: "read\n"},
		{name: "hold label", before: `"nodes":[]`, after: `"nodes":[{"name":"hold"}]`, wantErr: "no hold", wantCalls: "read\n"},
		{name: "unresolved thread", before: `"isResolved":true`, after: `"isResolved":false`, wantErr: "resolved", wantCalls: "read\n"},
		{name: "unknown resolution", before: `"isResolved":true`, after: `"isResolved":null`, wantErr: "resolved", wantCalls: "read\n"},
		{name: "partial evidence", before: `"hasNextPage":false`, after: `"hasNextPage":true`, wantErr: "complete list", wantCalls: "read\n"},
		{name: "read error", before: fixture, after: `{"errors":[{"message":"not accessible"}]}`, wantErr: "could not read", wantCalls: "read\n"},
		{name: "lowercase release into default", before: `"headRefName":"fix/example"`, after: `"headRefName":"release/1.2"`, wantErr: "a human must mark", wantCalls: "read\n"},
		{name: "lowercase release into non-default", before: `"headRefName":"fix/example","baseRefName":"main"`, after: `"headRefName":"release/1.2","baseRefName":"staging"`, wantErr: "a human must mark", wantCalls: "read\n"},
		{name: "uppercase release into default", before: `"headRefName":"fix/example"`, after: `"headRefName":"RELEASE/1.2"`, wantErr: "a human must mark", wantCalls: "read\n"},
		{name: "uppercase release into non-default", before: `"headRefName":"fix/example","baseRefName":"main"`, after: `"headRefName":"RELEASE/1.2","baseRefName":"staging"`, wantErr: "a human must mark", wantCalls: "read\n"},
		{name: "missing head ref", before: `"headRefName":"fix/example",`, wantErr: "could not read", wantCalls: "read\n"},
		{name: "missing base ref", before: `"baseRefName":"main",`, wantErr: "could not read", wantCalls: "read\n"},
		{name: "undo without lookup", args: []string{"pr", "ready", "7", "--undo"}, wantCalls: "mutate\n"},
		{name: "ambiguous ready", args: []string{"pr", "ready"}, wantErr: "identify the pull request"},
	} {
		const repo = "acme/app"
		t.Run(tc.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("GH_CALLS", calls)
			t.Setenv("GH_READY_RESPONSE", strings.Replace(strings.Replace(fixture, tc.before, tc.after, 1), "acme/app", repo, 1))
			args := tc.args
			if args == nil {
				args = []string{"pr", "ready", "7", "-R", repo}
			}
			_, err := ghGuard(args, mapEnv(map[string]string{"PATH": dir, "GH_HOST": "github.com"}), nil, nil, nil)
			got, _ := os.ReadFile(calls)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) || string(got) != tc.wantCalls {
				t.Fatalf("err=%v calls=%q, want err containing %q and calls=%q", err, got, tc.wantErr, tc.wantCalls)
			}
		})
	}
}

func TestGHGuardTevoPushEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh")
	}
	const repo = "tevo-studio/example"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const humanHead = "cccccccccccccccccccccccccccccccccccccccc"
	const base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	dir := t.TempDir()
	writeGHFixture(t, filepath.Join(dir, "gh"), `#!/bin/sh
case "$1" in
 api) printf '%s' "$GH_READY_RESPONSE" ;;
 pr) echo mutate > "$GH_CALLS" ;;
esac
`)
	for _, tc := range []struct {
		name, author, head, recorded string
		allowed                      bool
	}{
		{"neutral author and recorded run", "Tevo Studio", head, head, true},
		{"neutral author without record", "Tevo Studio", head, "", false},
		{"person added a commit and got another PASS", "A person", humanHead, head, false},
		{"legacy author and recorded run", "DevPool (Multica)", head, head, true},
		{"legacy author without record", "DevPool (Multica)", head, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				recorded := r.URL.Path == "/repo/git-push-evidence" && r.Header.Get("Authorization") == "Bearer test-task" &&
					q.Get("head") == tc.recorded && q.Get("base") == base && q.Get("repo") == repo &&
					q.Get("ref") == "refs/heads/feature" && q.Get("author") == "DevPool" &&
					q.Get("bot") == "example-app" && q.Get("lab") == "openai"
				_ = json.NewEncoder(w).Encode(map[string]bool{"recorded": recorded})
			}))
			defer server.Close()
			port := strings.TrimPrefix(server.URL, "http://127.0.0.1:")
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("GH_CALLS", calls)
			const fixture = `{"data":{"repository":{"nameWithOwner":"REPO","pullRequest":{
				"number":7,"state":"OPEN","isDraft":true,"headRefOid":"HEAD","baseRefOid":"BASE",
				"headRefName":"feature","baseRefName":"main","mergeable":"MERGEABLE",
				"author":{"login":"example-app","__typename":"Bot"},"headRepository":{"nameWithOwner":"REPO"},
				"labels":{"pageInfo":{"hasNextPage":false},"nodes":[]},
				"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]},
				"comments":{"nodes":[{"author":{"login":"re-cheese-dev","__typename":"Bot"},
					"createdAt":"2026-12-29T00:00:00Z","body":"ReviewMan (Claude) reviewed HEAD: PASS\nBase: BASE · Reviewer: ReviewMan (Anthropic) · Author: DevPool (OpenAI)"}]},
				"timelineItems":{"nodes":[]},
				"commits":{"pageInfo":{"hasNextPage":false},"nodes":[{"commit":{"author":{"name":"AUTHOR"}}}]},
				"head":{"nodes":[{"commit":{"oid":"HEAD","statusCheckRollup":{"state":"SUCCESS"}}}]}
			}}}}`
			t.Setenv("GH_READY_RESPONSE", strings.NewReplacer("REPO", repo, "HEAD", tc.head, "BASE", base, "AUTHOR", tc.author).Replace(fixture))
			env := mapEnv(map[string]string{"PATH": dir, "GH_HOST": "github.com", "MULTICA_DAEMON_PORT": port, "MULTICA_TOKEN": "test-task"})
			_, err := ghGuard([]string{"pr", "ready", "7", "-R", repo}, env, nil, nil, nil)
			got, _ := os.ReadFile(calls)
			if tc.allowed {
				if err != nil || string(got) != "mutate\n" {
					t.Fatalf("ready: %v, GitHub mutation: %q", err, got)
				}
			} else if err == nil || !strings.Contains(err.Error(), "current pull request head was pushed") || len(got) != 0 {
				t.Fatalf("expected missing evidence refusal without mutation: %v, calls %q", err, got)
			}
		})
	}
}
