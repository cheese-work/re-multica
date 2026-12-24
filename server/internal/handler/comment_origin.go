package handler

import (
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
)

// Values of comment.actor_source. NULL means unknown.
const (
	commentSourceMCP = "mcp"
	// commentSourceSession is a signed-in session: the web, desktop or mobile
	// app, or anything else holding that session's credential.
	commentSourceSession = "session"
	// commentSourceToken is a personal access token: the CLI and API scripts.
	commentSourceToken = "token"
)

// commentOrigin derives a comment's origin from how the request was
// authenticated, never from anything the client says about itself. The session
// and token values describe a person's comment only; an agent's authorship is
// already in author_type.
func commentOrigin(r *http.Request, authorType string) (source, label pgtype.Text) {
	text := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }
	switch {
	case r.Header.Get("X-Actor-Source") == commentSourceMCP:
		return text(commentSourceMCP), text(strings.TrimSpace(middleware.MCPClientLabelFromContext(r.Context())))
	case authorType != "member":
	case middleware.IsPersonalAccessToken(r.Context()):
		return text(commentSourceToken), label
	case middleware.IsLoginSession(r.Context()):
		return text(commentSourceSession), label
	}
	return source, label
}

// commentEditOrigin is the origin an edit leaves behind. Text rewritten with a
// token is no longer what the person typed, so it takes the token's origin. A
// session edit returns NULL, which keeps the stored value.
func commentEditOrigin(r *http.Request, authorType string) (source, label pgtype.Text) {
	source, label = commentOrigin(r, authorType)
	if source.String == commentSourceSession {
		return pgtype.Text{}, pgtype.Text{}
	}
	return source, label
}
