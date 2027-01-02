package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Repo comes from host admission. WriteVerified is true only for an approved
// canary with branch-code execution disabled and verified by the host.
type Repo struct {
	WriteVerified bool
	DefaultBranch string
}

// Routes are host-only. The launch binds a single workspace, issue and repo set.
type Routes struct {
	Origin, TaskCredential, DaemonCredential, IssueIdentifier string
	Repos                                                     map[string]Repo
}

var (
	issueFields = regexp.MustCompile(`^[a-z_]+(,[a-z_]+)*$`)
	gitRoute    = regexp.MustCompile(`^/git/([a-z0-9_.-]+/[a-z0-9_.-]+)\.git/(info/refs|git-upload-pack|git-receive-pack)$`)
)

func additionalRoutes(id Identity, config Routes, transport http.RoundTripper, model http.Handler) http.Handler {
	repos := make(map[string]Repo, len(config.Repos))
	for name, repo := range config.Repos {
		repos[name] = repo
	}
	origin, err := url.Parse(config.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
		origin = nil
	}
	config.Repos = repos
	github := githubREST(id, origin, config, transport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query, hasQuery := strings.Cut(r.RequestURI, "?")
		if strings.HasPrefix(path, "/model/") {
			model.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(path, "/repos/") {
			github.ServeHTTP(w, r)
			return
		}
		status := http.StatusForbidden
		var repo, profile string
		defer func() {
			slog.Debug("isolated egress", "task", id.TaskID, "repo", repo, "profile", profile, "status", status)
		}()
		deny := func() { http.Error(w, "egress route denied", status) }
		if origin == nil || r.Context().Err() != nil || r.Header.Get("Upgrade") != "" ||
			(r.Method == http.MethodGet && r.ContentLength != 0) {
			deny()
			return
		}

		var target url.URL
		var body io.Reader
		contentType, responseType := "", "application/json"
		git := gitRoute.FindStringSubmatch(path)
		prefix := "refs/heads/rc-isolated/" + id.TaskID + "/"
		switch {
		case id.IssueID != "" && config.TaskCredential != "" && r.Method == http.MethodGet && validIssueQuery(query) &&
			(path == "/api/issues/"+id.IssueID || config.IssueIdentifier != "" && path == "/api/issues/"+config.IssueIdentifier):
			target = *origin
			target.Path = "/api/issues/" + id.IssueID
			target.RawQuery = query
		case git != nil:
			repo = git[1]
			policy, allowed := repos[repo]
			service, kind := git[2], "result"
			switch {
			case service == "info/refs" && r.Method == http.MethodGet && (query == "service=git-upload-pack" || query == "service=git-receive-pack"):
				service, kind = strings.TrimPrefix(query, "service="), "advertisement"
			case service != "info/refs" && r.Method == http.MethodPost && !hasQuery && r.ContentLength <= 128<<20:
				body = http.MaxBytesReader(w, r.Body, 128<<20)
				contentType = "application/x-" + service + "-request"
			default:
				deny()
				return
			}
			profile = "read"
			if !allowed || (service == "git-receive-pack" && !policy.canWrite(prefix)) {
				deny()
				return
			}
			if service == "git-receive-pack" {
				profile = "push"
				if body != nil {
					body = checkedPush(body, prefix, policy.DefaultBranch)
					if body == nil {
						deny()
						return
					}
				}
			}
			responseType = "application/x-" + service + "-" + kind
			target = url.URL{Scheme: "https", Host: "github.com", Path: "/" + repo + ".git/" + git[2], RawQuery: query}
		default:
			deny()
			return
		}
		status = http.StatusBadGateway
		ctx, cancel := context.WithTimeout(r.Context(), 9*time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body)
		if err != nil {
			deny()
			return
		}
		if contentType != "" {
			req.ContentLength = r.ContentLength
			req.Header.Set("Content-Type", contentType)
			if contentType == "application/x-git-upload-pack-request" && r.Header.Get("Content-Encoding") == "gzip" {
				req.Header.Set("Content-Encoding", "gzip")
			}
		}
		if profile == "" {
			req.Header.Set("Authorization", "Bearer "+config.TaskCredential)
			req.Header.Set("X-Workspace-ID", id.WorkspaceID)
		} else {
			token := mintRouteToken(ctx, transport, origin, id, config.DaemonCredential, repo, profile)
			if token == "" {
				deny()
				return
			}
			req.SetBasicAuth("x-access-token", token)
			if profile == "read" && r.Header.Get("Git-Protocol") == "version=2" {
				req.Header.Set("Git-Protocol", "version=2")
			}
		}
		res, err := transport.RoundTrip(req)
		if err != nil {
			deny()
			return
		}
		defer res.Body.Close()
		media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if res.StatusCode < 200 || res.StatusCode >= 300 || media != responseType {
			deny()
			return
		}
		status = res.StatusCode
		w.Header().Set("Content-Type", responseType)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		if _, err := io.Copy(w, res.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}

func mintRouteToken(ctx context.Context, transport http.RoundTripper, origin *url.URL, id Identity, credential, repo, profile string) string {
	if credential == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	target := *origin
	target.Path = "/api/daemon/workspaces/" + id.WorkspaceID + "/github/repo-token"
	payload, _ := json.Marshal(map[string]string{
		"task_id": id.TaskID, "purpose": "isolated-egress", "profile": profile, "repo_url": "https://github.com/" + repo,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	res, err := transport.RoundTrip(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	var grant struct {
		Managed            bool
		Owner, Repo, Token string
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&grant) != nil ||
		!grant.Managed || grant.Owner+"/"+grant.Repo != repo {
		return ""
	}
	return grant.Token
}

func validIssueQuery(raw string) bool {
	query, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	for key, values := range query {
		if len(values) != 1 || !(key == "include" && values[0] == "pinned_comments" ||
			key == "compact" && values[0] == "true" ||
			key == "fields" && issueFields.MatchString(values[0])) {
			return false
		}
	}
	return true
}
