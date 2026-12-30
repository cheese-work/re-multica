package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

func TestGraphQLQueryRepoURL(t *testing.T) {
	const widget = "https://github.com/acme/widget"
	literal := `query=query { repository(owner: "Acme", name: "widget") { id } }`
	vars := `query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){pullRequest(number:1){reviewThreads(first:50){nodes{isResolved}}}}}`
	graphql := func(extra ...string) []string { return append([]string{"api", "graphql"}, extra...) }

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"literal owner and name", graphql("-f", literal), widget},
		{"variables via -f", graphql("-f", vars, "-f", "owner=acme", "-f", "name=widget"), widget},
		{"variables via -F and long forms", graphql("--raw-field="+vars, "-F", "owner=acme", "--field", "name=widget"), widget},
		{"attached short flags", graphql("-f"+vars, "-Fowner=acme", "-f=name=widget"), widget},
		{"other variable name", graphql("-f", `query=query($o:String!,$repo:String!){r: repository(name:$repo, owner:$o){id}}`, "-f", "o=acme", "-f", "repo=widget"), widget},
		{"endpoint after flags", []string{"api", "-f", literal, "/graphql", "--jq", ".data"}, widget},
		{"same repository twice", graphql("-f", `query={a:repository(owner:"acme",name:"widget"){id} b:repository(owner:"acme",name:"widget"){url}}`), widget},
		{"nested repository selection", graphql("-f", `query={repository(owner:"acme",name:"widget"){pullRequests(first:1){nodes{repository{name}}}}}`), widget},
		{"name only in a string or comment", graphql("-f", "query={ # repository(owner:\"a\",name:\"b\")\n search(query:\"repository(owner:\\\"a\\\",name:\\\"b\\\")\", type:ISSUE, first:1){issueCount} }"), ""},
		{"two repositories", graphql("-f", `query={a:repository(owner:"acme",name:"widget"){id} b:repository(owner:"acme",name:"other"){id}}`), ""},
		{"one known, one unknown", graphql("-f", `query={repository(owner:"acme",name:"widget"){id} organization(login:"acme"){repository(name:"other"){id}}}`), ""},
		{"no repository", graphql("-f", `query={viewer{login}}`), ""},
		{"missing variable", graphql("-f", vars, "-f", "owner=acme"), ""},
		{"gh placeholder", graphql("-f", vars, "-F", "owner={owner}", "-F", "name={repo}"), ""},
		{"mutation", graphql("-f", `query=mutation { updateRepository(input:{repositoryId:"x"}) { repository(owner:"acme",name:"widget"){id} } }`), ""},
		{"body from --input", graphql("-f", literal, "--input", "body.json"), ""},
		{"not graphql", []string{"api", "repos/acme/other", "-f", literal}, ""},
		{"not api", []string{"pr", "comment", "1", "-f", literal}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := graphQLQueryRepoURL(tc.args); got != tc.want {
				t.Errorf("graphQLQueryRepoURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRequestGHProxyAuth_GraphQLRepo(t *testing.T) {
	const covered = "https://github.com/acme/widget"
	const outside = "https://github.com/other/thing"
	const cwdRepo = "https://github.com/acme/cwd"
	const deferred = "https://github.com/acme/deferred"
	var asked []string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ghProxyAuthRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked = append(asked, req.RepoURL)
		if req.RepoURL == deferred && req.ReadBucket == "graphql" {
			http.Error(w, "GitHub read deferred", http.StatusTooManyRequests)
			return
		}
		resp := ghProxyAuthResponse{Mode: "host_fallback"}
		if req.RepoURL == covered {
			resp = ghProxyAuthResponse{Mode: "bot", Token: "app-token"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer daemon.Close()
	u, err := url.Parse(daemon.URL)
	if err != nil {
		t.Fatal(err)
	}

	query := func(owner, name string) []string {
		return []string{"api", "graphql", "-f", `query={repository(owner:"` + owner + `",name:"` + name + `"){id}}`}
	}
	cases := []struct {
		name      string
		args      []string
		envGHRepo string
		wantMode  string
		wantAsked []string
	}{
		{"covered repository", query("acme", "widget"), "", "bot", []string{covered}},
		{"deferred reads cannot switch repositories", query("acme", "deferred"), "acme/cwd", "blocked", []string{deferred}},
		{"covered repository beats GH_REPO", query("acme", "widget"), "acme/cwd", "bot", []string{covered}},
		{"outside the App keeps today's target", query("other", "thing"), "acme/cwd", "host_fallback", []string{outside, cwdRepo}},
		{"no repository keeps today's target", []string{"api", "graphql", "-f", "query={viewer{login}}"}, "acme/cwd", "host_fallback", []string{cwdRepo}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			asked = nil
			resp, err := requestGHProxyAuth(u.Port(), "task-token", classifyGHInvocation(tc.args, tc.envGHRepo, ""))
			if err != nil {
				t.Fatal(err)
			}
			if resp.Mode != tc.wantMode {
				t.Errorf("Mode = %q, want %q", resp.Mode, tc.wantMode)
			}
			if !slices.Equal(asked, tc.wantAsked) {
				t.Errorf("daemon asked for %q, want %q", asked, tc.wantAsked)
			}
		})
	}
}

// GraphQL ends a comment at CR, LF or CRLF. Reading past a CR would hide the
// mutation after it and pick the App token for a write.
func TestGraphQLCommentLineTerminators(t *testing.T) {
	const widget = "https://github.com/acme/widget"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ghProxyAuthRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := ghProxyAuthResponse{Mode: "host_fallback"}
		if req.RepoURL == widget {
			resp = ghProxyAuthResponse{Mode: "bot", Token: "app-token"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer daemon.Close()
	u, err := url.Parse(daemon.URL)
	if err != nil {
		t.Fatal(err)
	}

	read := `{repository(owner:"acme",name:"widget"){id}}`
	write := `mutation{addStar(input:{starrableId:"x"}){clientMutationId}}` + "\nquery Q" + read
	for name, eol := range map[string]string{"CR": "\r", "LF": "\n", "CRLF": "\r\n"} {
		for _, tc := range []struct{ kind, document, wantRepo, wantMode string }{
			{"read", read, widget, "bot"},
			{"mutation", write, "", "host_fallback"},
		} {
			t.Run(name+" "+tc.kind, func(t *testing.T) {
				args := []string{"api", "graphql", "-f", "query=# note" + eol + tc.document}
				if got, _ := graphQLQueryRepoURL(args); got != tc.wantRepo {
					t.Errorf("graphQLQueryRepoURL = %q, want %q", got, tc.wantRepo)
				}
				resp, err := requestGHProxyAuth(u.Port(), "task-token", classifyGHInvocation(args, "", ""))
				if err != nil {
					t.Fatal(err)
				}
				if resp.Mode != tc.wantMode {
					t.Errorf("Mode = %q, want %q", resp.Mode, tc.wantMode)
				}
			})
		}
	}
}

func TestRequestGHProxyAuth_IDOnlyThread(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := ghProxyAuthResponse{Mode: "host_fallback"}
		if ids, ok := req["review_thread_ids"].([]any); ok && len(ids) == 1 && ids[0] == "T1" {
			resp = ghProxyAuthResponse{Mode: "bot", Token: "scoped-token"}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer daemon.Close()
	u, _ := url.Parse(daemon.URL)
	for _, op := range []string{"resolveReviewThread", "unresolveReviewThread"} {
		args := []string{"api", "graphql", "-f", `query=mutation($id:ID!){` + op + `(input:{threadId:$id}){thread{isResolved}}}`, "-f", "id=T1"}
		got, err := requestGHProxyAuth(u.Port(), "run", classifyGHInvocation(args, "", ""))
		if err != nil || got.Mode != "bot" {
			t.Errorf("%s mode=%s err=%v; want scoped App token", op, got.Mode, err)
		}
	}
}

func TestGraphQLReviewThreadIDs_ConservativeBoundary(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{`mutation { resolveReviewThread(input:{threadId:"T1"}){thread{id isResolved}} }`, true},
		{"mutation M { # comment\r a:unresolveReviewThread(input:{threadId:\"T1\"}){thread{isResolved}} }", true},
		{`mutation {a:resolveReviewThread(input:{threadId:"T1"}){thread{isResolved}} b:unresolveReviewThread(input:{threadId:"T2"}){thread{isResolved}}}`, true},
		{`mutation{addStar(input:{starrableId:"T1"}){clientMutationId}}`, false},
		{`mutation{resolveReviewThread(input:{threadId:"T1"}){thread{id}} addStar(input:{starrableId:"T1"}){clientMutationId}}`, false},
		{`mutation{resolveReviewThread(input:{threadId:$missing}){thread{id}}}`, false},
		{`mutation{resolveReviewThread(input:{threadId:"T1"}){thread{id}}} query{viewer{login}}`, false},
		{`mutation{resolveReviewThread(input:{threadId:"T1"}){...Result}} fragment Result on ResolveReviewThreadPayload{thread{id}}`, false},
		{`mutation($input:ResolveReviewThreadInput!){resolveReviewThread(input:$input){thread{id}}}`, false},
		{`query{node(id:"T1"){id}}`, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			got := graphQLReviewThreadIDs([]string{"api", "graphql", "-f", "query=" + tc.query})
			if (len(got) > 0) != tc.want {
				t.Fatalf("ids=%v want recognized=%v", got, tc.want)
			}
		})
	}
	if ids := graphQLReviewThreadIDs([]string{"api", "graphql", "--input", "body.json"}); len(ids) > 0 {
		t.Fatal(ids)
	}
}

func TestGHProxyReadAdmissionClassification(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"pr", "list"}, "mixed"},
		{[]string{"pr", "ready"}, ""},
		{[]string{"pr", "create"}, ""},
		{[]string{"pr", "edit"}, ""},
		{[]string{"pr", "merge"}, ""},
		{[]string{"api", "repos/o/r/pulls"}, "core"},
		{[]string{"api", "repos/o/r/pulls", "-F", "title=change"}, ""},
		{[]string{"api", "repos/o/r/pulls", "--input=-"}, ""},
		{[]string{"api", "repos/o/r/pulls", "--method=GET", "-f", "state=closed"}, "core"},
		{[]string{"api", "repos/o/r/pulls/1", "-XPATCH"}, ""},
		{[]string{"api", "-iXDELETE", "repos/o/r/pulls/1"}, ""},
		{[]string{"api", "-iX", "GET", "repos/o/r/pulls"}, "core"},
		{[]string{"api", "-if", "title=change", "repos/o/r/pulls"}, ""},
		{[]string{"api", "graphql", "-f", `query=query{repository(owner:"o",name:"r"){name}}`}, "graphql"},
		{[]string{"api", "graphql", "-f", `query={viewer{login}}`}, "graphql"},
		{[]string{"api", "graphql", "-f", `query=mutation{closePullRequest(input:{pullRequestId:"a"}){clientMutationId}}`}, ""},
	} {
		info := classifyGHInvocation(tc.args, "o/r", "")
		if info.ReadBucket != tc.want {
			t.Errorf("%q: read bucket %q, want %q", tc.args, info.ReadBucket, tc.want)
		}
	}
}
