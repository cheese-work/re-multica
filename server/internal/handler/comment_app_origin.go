package handler

import (
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/multica-ai/multica/server/internal/agentquestion"
)

// Scan Markdown source to include shell examples. Rendered inline card
// fields can have Markdown escapes in variable names.
var commentAppURL = regexp.MustCompile(`(?i)(\bMULTICA\\?_APP\\?_URL=|--server-url(?:=|[ \t]+))?["']?(https?://(?:\[[0-9a-f:.]+\])?[^\s<>"'\x60()\[\]\\]*)`)

func refuseNonCanonicalAppLinks(w http.ResponseWriter, authorType, content string, question *agentquestion.Payload) bool {
	if authorType != "agent" {
		return false
	}
	canonical := parseCommentAppURL(os.Getenv("MULTICA_CANONICAL_APP_ORIGIN"))
	if canonical == nil || (canonical.Path != "" && canonical.Path != "/") || canonical.RawQuery != "" || canonical.Fragment != "" || canonical.User != nil {
		return false
	}
	canonicalOrigin := commentURLOrigin(canonical)
	alternateOrigins := make(map[string]bool, 2)
	for _, setting := range []string{"MULTICA_APP_URL", "FRONTEND_ORIGIN"} {
		if u := parseCommentAppURL(os.Getenv(setting)); u != nil && commentURLOrigin(u) != canonicalOrigin {
			alternateOrigins[commentURLOrigin(u)] = true
		}
	}
	if len(alternateOrigins) == 0 {
		return false
	}
	serverURL, _ := daemonSetupURLsFromEnv()
	var serverOrigin string
	if u := parseCommentAppURL(serverURL); u != nil {
		serverOrigin = commentURLOrigin(u)
	}

	// These structured card fields are absent from the initial Markdown.
	if question != nil {
		if question.Scope != nil {
			content += "\n" + question.Scope.Repo
		}
		if c := question.UIComparison; c != nil && c.CurrentPage != nil {
			content += "\n" + strings.Join(c.CurrentPage.Controls, "\n")
		}
	}
	for _, match := range commentAppURL.FindAllStringSubmatch(content, -1) {
		u := parseCommentAppURL(strings.TrimRight(match[2], ".,;!"))
		if u == nil || !alternateOrigins[commentURLOrigin(u)] {
			continue
		}
		if !strings.HasPrefix(strings.ToUpper(match[1]), "MULTICA") {
			p := path.Clean(u.Path)
			if p == "/api" || strings.HasPrefix(p, "/api/") || p == "/health" ||
				(strings.HasPrefix(match[1], "--server-url") && commentURLOrigin(u) == serverOrigin) {
				continue
			}
		}
		writeError(w, http.StatusBadRequest, "use "+canonical.Scheme+"://"+canonical.Host+" for app links and MULTICA_APP_URL")
		return true
	}
	return false
}

func parseCommentAppURL(raw string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil
	}
	return u
}

func commentURLOrigin(u *url.URL) string {
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	return u.Scheme + "://" + strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") + ":" + port
}
