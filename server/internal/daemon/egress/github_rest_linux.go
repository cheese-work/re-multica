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
	"sync/atomic"
	"time"
)

var githubRESTPath = regexp.MustCompile(`^/repos/([a-z0-9_.-]+/[a-z0-9_.-]+)(/pulls(/[1-9][0-9]*)?)?$`)

type draftPull struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Draft bool   `json:"draft"`
}

func checkedDraft(w http.ResponseWriter, r *http.Request, prefix, base string) (io.Reader, bool) {
	const maxDraft = 512 << 10
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDraft))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]any, 5)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, false
		}
		name, ok := key.(string)
		if !ok || fields[name] != nil {
			return nil, false
		}
		value, err := dec.Token()
		switch value.(type) {
		case string, bool:
			fields[name] = value
		default:
			return nil, false
		}
		if err != nil {
			return nil, false
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	title, _ := fields["title"].(string)
	body, hasBody := fields["body"].(string)
	head, _ := fields["head"].(string)
	requestedBase, _ := fields["base"].(string)
	draft, _ := fields["draft"].(bool)
	if len(fields) != 5 || !hasBody || strings.TrimSpace(title) == "" || requestedBase != base ||
		!draft || !taskRef("refs/heads/"+head, prefix, base) {
		return nil, false
	}
	payload, _ := json.Marshal(draftPull{Title: title, Body: body, Head: head, Base: base, Draft: true})
	return bytes.NewReader(payload), true
}

func githubREST(id Identity, origin *url.URL, config Routes, transport http.RoundTripper) http.HandlerFunc {
	var draftSubmitted atomic.Bool
	prefix := "refs/heads/rc-isolated/" + id.TaskID + "/"
	return func(w http.ResponseWriter, r *http.Request) {
		path := githubRESTPath.FindStringSubmatch(r.RequestURI)
		if origin == nil || path == nil || r.Context().Err() != nil || r.Header.Get("Upgrade") != "" {
			http.Error(w, "egress route denied", http.StatusForbidden)
			return
		}
		repo := path[1]
		status := http.StatusForbidden
		profile := "read"
		defer func() {
			slog.Debug("isolated egress", "task", id.TaskID, "repo", repo, "profile", profile, "status", status)
		}()
		deny := func() { http.Error(w, "egress route denied", status) }
		upstreamFailure := func() {
			status = http.StatusBadGateway
			http.Error(w, "egress upstream failed", status)
		}
		policy, inScope := config.Repos[repo]
		expected := http.StatusOK
		var body io.Reader
		switch {
		case inScope && r.Method == http.MethodGet && r.ContentLength == 0:
		case inScope && r.Method == http.MethodPost && path[2] == "/pulls" && policy.canWrite(prefix):
			checked, ok := checkedDraft(w, r, prefix, policy.DefaultBranch)
			if !ok || !draftSubmitted.CompareAndSwap(false, true) {
				deny()
				return
			}
			body, profile, expected = checked, "draft-pr", http.StatusCreated
		default:
			deny()
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		target := url.URL{Scheme: "https", Host: "api.github.com", Path: path[0]}
		req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body)
		if err != nil {
			if body != nil {
				draftSubmitted.Store(false)
			}
			upstreamFailure()
			return
		}
		token := mintRouteToken(ctx, transport, origin, id, config.DaemonCredential, repo, profile)
		if token == "" {
			if body != nil {
				draftSubmitted.Store(false)
			}
			upstreamFailure()
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		// Once dispatched, keep the slot consumed even if the outcome is unknown.
		res, err := transport.RoundTrip(req)
		if err != nil {
			upstreamFailure()
			return
		}
		defer res.Body.Close()
		media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if res.StatusCode != expected || (media != "application/json" && media != "application/vnd.github+json") {
			upstreamFailure()
			return
		}
		root := byte('{')
		if r.Method == http.MethodGet && path[2] == "/pulls" {
			root = '['
		}
		payload := checkedGitHubJSON(res.Body, root, token, config.DaemonCredential, config.TaskCredential)
		if payload == nil {
			upstreamFailure()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		status = expected
		w.WriteHeader(status)
		_, _ = w.Write(payload)
	}
}

func checkedGitHubJSON(body io.Reader, root byte, credentials ...string) []byte {
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(data) > limit || !json.Valid(data) {
		return nil
	}
	if bytes.TrimSpace(data)[0] != root {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if dec.Decode(&value) != nil || !sanitizeGitHubJSON(value, credentials) {
		return nil
	}
	payload, _ := json.Marshal(value)
	return payload
}

func sanitizeGitHubJSON(value any, credentials []string) bool {
	switch value := value.(type) {
	case map[string]any:
		delete(value, "temp_clone_token")
		for key, child := range value {
			if !sanitizeGitHubJSON(key, credentials) || !sanitizeGitHubJSON(child, credentials) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !sanitizeGitHubJSON(child, credentials) {
				return false
			}
		}
	case string:
		for _, credential := range credentials {
			if credential != "" && strings.Contains(value, credential) {
				return false
			}
		}
	}
	return true
}
