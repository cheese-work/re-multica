package egress

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type routeTransport func(*http.Request) (*http.Response, error)

func (fn routeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestAdditionalRoutes(t *testing.T) {
	const product, canary = "owner/product", "owner/canary"
	id := Identity{WorkspaceID: "workspace", IssueID: "issue", TaskID: "task"}
	routes := Routes{
		Origin: "https://multica.example", TaskCredential: "host-task", DaemonCredential: "host-daemon",
		IssueIdentifier: "RC-42", Repos: map[string]Repo{product: {}, canary: {WriteVerified: true, DefaultBranch: "main"}},
	}
	cases := []struct {
		name, method, path, body string
		status                   int
		mint, upstream           string
	}{
		{"issue", "GET", "/api/issues/RC-42?include=pinned_comments", "", 200, "", "multica.example/api/issues/issue"},
		{"unsupported issue query", "GET", "/api/issues/RC-42?include=members", "", 403, "", ""},
		{"other issue", "GET", "/api/issues/RC-43", "", 403, "", ""},
		{"fetch discovery", "GET", "/git/" + product + ".git/info/refs?service=git-upload-pack", "", 200, "read", "github.com/" + product + ".git/info/refs"},
		{"other repo", "GET", "/git/owner/other.git/info/refs?service=git-upload-pack", "", 403, "", ""},
		{"product push", "GET", "/git/" + product + ".git/info/refs?service=git-receive-pack", "", 403, "", ""},
		{"outside prefix", "POST", "/git/" + canary + ".git/git-receive-pack", pushPacket("refs/heads/main", ""), 403, "", ""},
		{"mixed refs", "POST", "/git/" + canary + ".git/git-receive-pack", pushPacket("refs/heads/rc-isolated/task/a", "refs/tags/v1"), 403, "", ""},
		{"product direct push", "POST", "/git/" + product + ".git/git-receive-pack", pushPacket("refs/heads/rc-isolated/task/a", ""), 403, "", ""},
		{"repeated ref", "POST", "/git/" + canary + ".git/git-receive-pack", pushPacket("refs/heads/rc-isolated/task/a", "refs/heads/rc-isolated/task/a"), 403, "", ""},
		{"probe with trailing bytes", "POST", "/git/" + canary + ".git/git-receive-pack", "0000PACK", 403, "", ""},
		{"product probe", "POST", "/git/" + product + ".git/git-receive-pack", "0000", 403, "", ""},
		{"malformed push", "POST", "/git/" + canary + ".git/git-receive-pack", "zzzz", 403, "", ""},
		{"push discovery", "GET", "/git/" + canary + ".git/info/refs?service=git-receive-pack", "", 200, "push", "github.com/" + canary + ".git/info/refs"},
		{"push", "POST", "/git/" + canary + ".git/git-receive-pack", pushPacket("refs/heads/rc-isolated/task/a", ""), 200, "push", "github.com/" + canary + ".git/git-receive-pack"},
		{"redirect", "POST", "/git/" + product + ".git/git-upload-pack", "", 502, "read", "github.com/" + product + ".git/git-upload-pack"},
		{"failed mint", "GET", "/git/" + product + ".git/info/refs?service=git-upload-pack", "", 502, "read", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mint, upstream string
			transport := routeTransport(func(r *http.Request) (*http.Response, error) {
				status, media, body := 200, "application/json", "{}"
				auth := r.Header.Get("Authorization")
				switch {
				case strings.HasSuffix(r.URL.Path, "/github/repo-token"):
					if mint != "" || r.URL.Host != "multica.example" || auth != "Bearer host-daemon" {
						t.Error("unexpected mint transport")
					}
					var fields map[string]string
					_ = json.NewDecoder(r.Body).Decode(&fields)
					mint = fields["profile"]
					repo := product
					if strings.Contains(tc.path, canary) {
						repo = canary
					}
					if fields["task_id"] != "task" || fields["purpose"] != "isolated-egress" ||
						fields["repo_url"] != "https://github.com/"+repo {
						t.Errorf("unexpected mint payload: %v", fields)
					}
					body = `{"managed":true,"owner":"owner","repo":"` + strings.TrimPrefix(repo, "owner/") + `","token":"host-repo"}`
					if tc.name == "failed mint" {
						status = 404
					}
				default:
					if upstream != "" || r.Header.Get("Cookie") != "" {
						t.Error("unexpected second call or forwarded cookie")
					}
					upstream = r.URL.Host + r.URL.Path
					switch r.URL.Host {
					case "multica.example":
						if auth != "Bearer host-task" || r.Header.Get("X-Workspace-ID") != "workspace" || r.URL.RawQuery != "include=pinned_comments" {
							t.Error("issue credential or workspace mismatch")
						}
					case "github.com":
						if user, token, ok := r.BasicAuth(); !ok || user != "x-access-token" || token != "host-repo" {
							t.Error("git credential mismatch")
						}
						media = "application/x-git-upload-pack-advertisement"
						if tc.name == "push discovery" {
							media = "application/x-git-receive-pack-advertisement"
						}
						if tc.name == "push" {
							media = "application/x-git-receive-pack-result"
							actual, _ := io.ReadAll(r.Body)
							if string(actual) != tc.body {
								t.Error("push body changed")
							}
						}
					}
					if tc.name == "redirect" {
						status, body = 302, "fixture-secret"
					}
				}
				return &http.Response{StatusCode: status, Header: http.Header{
					"Content-Type": {media}, "Location": {"https://untrusted.example/"}, "Set-Cookie": {"fixture-secret"},
				}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			handler := additionalRoutes(id, routes, transport, http.NotFoundHandler())
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)).WithContext(context.Background())
			r.Header.Set("Cookie", "client")
			r.Header.Set("Authorization", "Bearer placeholder")
			r.Header.Set("X-Workspace-ID", "another")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status || mint != tc.mint || upstream != tc.upstream || w.Header().Get("Location") != "" ||
				w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "fixture-secret") {
				t.Errorf("status=%d mint=%q upstream=%q headers=%v body=%q", w.Code, mint, upstream, w.Header(), w.Body.String())
			}
		})
	}
}

func pushPacket(ref, extra string) string {
	line := strings.Repeat("1", 40) + " " + strings.Repeat("2", 40) + " "
	packet := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	body := packet(line + ref + "\x00report-status side-band-64k")
	if extra != "" {
		body += packet(line + extra)
	}
	return body + "0000PACK"
}
