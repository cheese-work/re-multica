package handler

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

var docPrefix = regexp.MustCompile(`^(\p{Nd}+[.)][\s\p{Z}\v\x{85}]|\[|[A-Z]{2,5}-\p{Nd}+)`)

// Opt in one workspace only after seven days of verified lint observations.
func validWorkspaceDoc(w http.ResponseWriter, workspace, actor, visibility, title string, inFolder bool) bool {
	if actor != "agent" || visibility != "workspace" || workspace == "" || os.Getenv("MULTICA_DOC_POLICY_WORKSPACE") != workspace {
		return true
	}
	if inFolder && (strings.HasPrefix(title, "Standing Approvals") || (utf8.RuneCountInString(title) <= 60 && !docPrefix.MatchString(title))) {
		return true
	}
	writeError(w, http.StatusBadRequest, "Choose a folder and a title of at most 60 characters without a list number, issue key or opening bracket. Example: Prod-1 · Nhập thiết kế vào Cooper")
	return false
}
