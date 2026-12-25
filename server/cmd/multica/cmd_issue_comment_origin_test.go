package main

import "testing"

func TestCommentAuthorCellShowsRecordedOrigin(t *testing.T) {
	var actors actorDisplayLookup
	c := map[string]any{"author_type": "member", "author_id": "u1"}
	plain := actors.actor("member", "u1")
	if got := commentAuthorCell(actors, c); got != plain {
		t.Fatalf("no origin: %q, want %q", got, plain)
	}
	c["actor_source"] = "token"
	if got := commentAuthorCell(actors, c); got != plain+" (via token)" {
		t.Fatalf("token origin: %q, want %q", got, plain+" (via token)")
	}
}
