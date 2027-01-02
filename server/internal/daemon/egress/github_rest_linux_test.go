package egress

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestGitHubRESTSocket(t *testing.T) {
	const (
		repo       = "/repos/owner/canary"
		draft      = `{"title":"Draft","body":"Details","head":"rc-isolated/task/topic","base":"main","draft":true}`
		marker     = "fixture-installation-token"
		cloneToken = "fixture-upstream-clone-token"
	)
	binary := filepath.Join(t.TempDir(), "gh")
	if out, err := exec.Command("go", "build", "-o", binary, "../../../cmd/egress-gh").CombinedOutput(); err != nil {
		t.Fatalf("build adapter: %v %s", err, out)
	}
	cases := []struct {
		name, method, path, payload string
		status, mints, requests     int
	}{
		{"repo", "GET", repo, "", 200, 1, 1},
		{"list", "GET", repo + "/pulls", "", 200, 1, 1},
		{"one", "GET", repo + "/pulls/42", "", 200, 1, 1},
		{"read product", "GET", "/repos/owner/product", "", 200, 1, 1},
		{"draft", "POST", repo + "/pulls", draft, 201, 1, 1},
		{"other repo", "GET", "/repos/owner/outside", "", 403, 0, 0},
		{"other method", "PATCH", repo + "/pulls/42", draft, 403, 0, 0},
		{"other path", "GET", repo + "/pulls/42/files", "", 403, 0, 0},
		{"query", "GET", repo + "/pulls?per_page=100", "", 403, 0, 0},
		{"post query", "POST", repo + "/pulls?draft=true", draft, 403, 0, 0},
		{"outside prefix", "POST", repo + "/pulls", strings.Replace(draft, "/task/", "/other/", 1), 403, 0, 0},
		{"fork", "POST", repo + "/pulls", strings.Replace(draft, "rc-isolated/", "fork:rc-isolated/", 1), 403, 0, 0},
		{"head repo", "POST", repo + "/pulls", `{"head_repo":"fork",` + draft[1:], 403, 0, 0},
		{"base", "POST", repo + "/pulls", strings.Replace(draft, "main", "release", 1), 403, 0, 0},
		{"not draft", "POST", repo + "/pulls", strings.Replace(draft, "true", "false", 1), 403, 0, 0},
		{"duplicate draft", "POST", repo + "/pulls", `{"draft":false,` + draft[1:], 403, 0, 0},
		{"product", "POST", "/repos/owner/product/pulls", draft, 403, 0, 0},
		{"redirect", "GET", repo, "", 502, 1, 1},
		{"failed mint", "GET", repo, "", 502, 1, 0},
		{"echo", "GET", repo, "", 502, 1, 1},
		{"one draft", "POST", repo + "/pulls", draft, 201, 1, 1},
		{"draft mint retry", "POST", repo + "/pulls", draft, 502, 2, 1},
		{"draft ambiguous", "POST", repo + "/pulls", draft, 502, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, viaCLI := range []bool{false, true} {
				name := "socket"
				if viaCLI {
					name = "gh"
				}
				t.Run(name, func(t *testing.T) {
					var mu sync.Mutex
					var mints, requests int
					reply := `{"full_name":"owner/canary"}`
					upstream := `{"full_name":"owner/canary","temp_clone_token":"` + cloneToken + `"}`
					if strings.Contains(tc.path, "/pulls") {
						reply = `{"base":{"repo":{"id":2}},"head":{"repo":{"id":1}},"number":42}`
						upstream = `{"base":{"repo":{"id":2,"temp_clone_token":"` + cloneToken +
							`"}},"head":{"repo":{"id":1,"temp_clone_tok\u0065n":"` + cloneToken + `"}},"number":42}`
					}
					if tc.name == "list" {
						reply = "[" + reply + "]"
						upstream = "[" + upstream + "]"
					}
					transport := routeTransport(func(r *http.Request) (*http.Response, error) {
						mu.Lock()
						defer mu.Unlock()
						status, body := 200, upstream
						if strings.HasSuffix(r.URL.Path, "/github/repo-token") {
							mints++
							var fields map[string]string
							if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
								t.Error(err)
							}
							profile := "read"
							if tc.method == "POST" {
								profile = "draft-pr"
							}
							repo := strings.Join(strings.Split(tc.path, "/")[2:4], "/")
							if fields["profile"] != profile || fields["repo_url"] != "https://github.com/"+repo ||
								fields["task_id"] != "task" || r.Header.Get("Authorization") != "Bearer host-daemon" {
								t.Error("wrong mint request")
							}
							body = fmt.Sprintf(`{"managed":true,"owner":"owner","repo":%q,"token":%q}`, strings.TrimPrefix(repo, "owner/"), marker)
							if tc.name == "failed mint" || tc.name == "draft mint retry" && mints == 1 {
								status = 403
							}
						} else {
							requests++
							if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" || r.URL.Path != tc.path ||
								r.URL.RawQuery != "" || r.Method != tc.method || r.Header.Get("Authorization") != "Bearer "+marker ||
								r.Header.Get("Cookie") != "" {
								t.Error("wrong upstream request")
							}
							if tc.method == "POST" {
								wire, _ := io.ReadAll(r.Body)
								if string(wire) != draft || r.ContentLength != int64(len(wire)) {
									t.Errorf("wrong regenerated payload: %q", wire)
								}
								status = 201
							}
							switch tc.name {
							case "draft ambiguous":
								return nil, fmt.Errorf("upstream disconnected: %s", marker)
							case "redirect":
								status, body = 302, marker
							case "echo":
								body = `{"body":"fixture-installation-\u0074oken"}`
							}
						}
						return &http.Response{StatusCode: status, Header: http.Header{
							"Content-Type": {"application/json"}, "Set-Cookie": {marker},
							"Location": {"https://elsewhere.invalid/" + marker},
						}, Body: io.NopCloser(strings.NewReader(body))}, nil
					})
					id := Identity{WorkspaceID: "workspace", TaskID: "task"}
					config := Routes{Origin: "https://multica.example", DaemonCredential: "host-daemon",
						Repos: map[string]Repo{"owner/canary": {WriteVerified: true, DefaultBranch: "main"}, "owner/product": {}}}
					socket := filepath.Join(t.TempDir(), "data")
					listener, err := net.Listen("unix", socket)
					if err != nil {
						t.Fatal(err)
					}
					server := &http.Server{Handler: additionalRoutes(id, config, transport, http.NotFoundHandler())}
					t.Cleanup(func() { _ = server.Close() })
					go server.Serve(listener)
					call := func(want int) {
						if viaCLI {
							args := []string{"api", strings.TrimPrefix(tc.path, "/")}
							if tc.method != "GET" {
								args = append(args, "-X", tc.method, "--input", "-")
							}
							cmd := exec.Command(binary, args...)
							cmd.Env = append(os.Environ(), "RC_EGRESS_SOCKET="+socket, "GH_TOKEN=client", "HTTPS_PROXY=http://elsewhere.invalid")
							cmd.Stdin = strings.NewReader(tc.payload)
							out, err := cmd.CombinedOutput()
							if want < 300 {
								if err != nil || string(out) != reply+"\n" {
									t.Fatalf("gh failed: %v %q", err, out)
								}
							} else if _, ok := err.(*exec.ExitError); !ok || !strings.HasPrefix(string(out), "gh:") || strings.Contains(string(out), marker) {
								t.Fatalf("gh did not refuse safely: %v %q", err, out)
							}
							return
						}
						client := unixClient(socket)
						req, err := http.NewRequestWithContext(context.Background(), tc.method, "http://socket"+tc.path, strings.NewReader(tc.payload))
						if err != nil {
							t.Fatal(err)
						}
						req.Header.Set("Authorization", "Bearer client")
						req.Header.Set("Cookie", "client")
						res, err := client.Do(req)
						if err != nil {
							t.Fatal(err)
						}
						defer res.Body.Close()
						body, _ := io.ReadAll(res.Body)
						if res.StatusCode != want || strings.Contains(string(body), marker) || res.Header.Get("Location") != "" ||
							res.Header.Get("Set-Cookie") != "" || want < 300 && string(body) != reply {
							t.Fatalf("status=%d body=%q headers=%v, want %d", res.StatusCode, body, res.Header, want)
						}
					}
					call(tc.status)
					switch tc.name {
					case "one draft", "draft ambiguous":
						call(403)
					case "draft mint retry":
						call(201)
					}
					mu.Lock()
					defer mu.Unlock()
					if mints != tc.mints || requests != tc.requests {
						t.Errorf("mints=%d requests=%d, want %d/%d", mints, requests, tc.mints, tc.requests)
					}
				})
			}
		})
	}
}
