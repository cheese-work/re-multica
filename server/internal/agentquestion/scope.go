package agentquestion

import (
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Scope ties a question to one repository file (RC-678). A member's answer is
// repeated to later runs that name the file, for as long as its content is
// still the blob the question was asked about.
type Scope struct {
	Repo    string `json:"repo"`
	Path    string `json:"path"`
	BlobSHA string `json:"blob_sha"`
}

const maxScopeLen = 300

var blobPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// RepoKey compares repository URLs without credentials, a trailing slash or
// the ".git" suffix.
func RepoKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if u, err := url.Parse(raw); err == nil && strings.HasPrefix(u.Scheme, "http") {
		u.User = nil
		raw = u.String()
	}
	return strings.TrimSuffix(strings.TrimSuffix(raw, "/"), ".git")
}

func normalizeScope(in *Scope) (*Scope, error) {
	if in == nil {
		return nil, nil
	}
	s := Scope{Repo: RepoKey(in.Repo), Path: in.Path, BlobSHA: in.BlobSHA}
	// Both values are shown in Markdown and in later prompts as one line.
	unsafe := func(v string) bool {
		return v == "" || len(v) > maxScopeLen || strings.ContainsAny(v, "`\r\n\x00")
	}
	if unsafe(s.Repo) || unsafe(s.Path) || path.Clean(s.Path) != s.Path || path.IsAbs(s.Path) ||
		s.Path == "." || s.Path == ".." || strings.HasPrefix(s.Path, "../") || !blobPattern.MatchString(s.BlobSHA) {
		return nil, errors.New("scope: give a repo, a repo-relative file path and its blob_sha")
	}
	return &s, nil
}
