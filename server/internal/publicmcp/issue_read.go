package publicmcp

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"
)

const (
	defaultLatestComments = 3
	defaultThreadComments = 20
	maxCommentLimit       = 50
)

// threadStatKeys are the per-thread fields a roots_only summary carries. A
// thread-index entry keeps them even when its body is shown elsewhere.
var threadStatKeys = []string{
	"reply_count", "last_activity_at", "thread_resolved", "resolution_id",
	"resolution_content", "resolution_content_truncated", "folded_count",
}

// latestComments returns the newest limit comments across roots and replies,
// chronological, each tagged with the root id to pass as thread_id. A comment's
// thread has last_activity_at >= its created_at, so only the limit most
// recently active threads, plus threads tied with the limit-th on that
// timestamp, can hold one. Reply-free roots come straight from the summaries;
// others are read with a bounded tail, at most 2*limit reads. A failed or
// capped thread read falls back to its root summary and reports partial
// instead of failing the whole issue read.
func (s *Service) latestComments(ctx context.Context, cc *callContext, ws workspaceSummary, issueID string, roots []map[string]any, limit int) (out []map[string]any, partial bool) {
	ranked := append([]map[string]any(nil), roots...)
	sort.SliceStable(ranked, func(i, j int) bool {
		return newerThan(ranked[i], ranked[j], "last_activity_at")
	})
	var candidates []map[string]any
	reads := 0
	for i, root := range ranked {
		// Equal timestamps continue past the boundary: the id tie-break of
		// the ranking says nothing about the ids of the comments inside.
		if i >= limit && parseTime(ranked[limit-1]["last_activity_at"]).After(parseTime(root["last_activity_at"])) {
			break
		}
		rootID := stringVal(root["id"])
		if intVal(root["reply_count"]) == 0 {
			candidates = append(candidates, root)
			continue
		}
		if reads == 2*limit {
			partial = true
			candidates = append(candidates, root)
			continue
		}
		reads++
		params := url.Values{}
		params.Set("compact", "true")
		params.Set("summary", "true")
		params.Set("thread", rootID)
		params.Set("tail", strconv.Itoa(limit))
		var thread []map[string]any
		if err := s.invokeJSON(ctx, cc, http.MethodGet, "/api/issues/"+url.PathEscape(issueID)+"/comments?"+params.Encode(), ws.ID, nil, nil, &thread); err != nil {
			partial = true
			candidates = append(candidates, root)
			continue
		}
		for _, c := range thread {
			c["thread_id"] = rootID
			candidates = append(candidates, c)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return newerThan(candidates[i], candidates[j], "created_at")
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	out = make([]map[string]any, 0, len(candidates))
	for i := len(candidates) - 1; i >= 0; i-- {
		c := maps.Clone(candidates[i])
		if _, ok := c["thread_id"]; !ok {
			c["thread_id"] = c["id"]
		}
		for _, k := range threadStatKeys {
			delete(c, k)
		}
		out = append(out, c)
	}
	return out, partial
}

// newerThan orders by the timestamp key descending, then id descending, so
// equal timestamps resolve the same way on every read.
func newerThan(a, b map[string]any, key string) bool {
	ta, tb := parseTime(a[key]), parseTime(b[key])
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	return stringVal(a["id"]) > stringVal(b["id"])
}

func parseTime(v any) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, stringVal(v))
	return t
}

// payloadDedup emits every attachment and comment in full once per get_issue
// response. Sections are visited in reading order; a later occurrence keeps
// only its id (and its comment association) and points at the earlier copy.
type payloadDedup struct {
	attachments map[string]bool
	shown       map[string]string // comment id -> section holding the full copy
}

func newPayloadDedup() *payloadDedup {
	return &payloadDedup{attachments: map[string]bool{}, shown: map[string]string{}}
}

// issueAttachments drops repeated ids from the issue-level list and records
// the rest, so comments can reference them. Distinct files sharing a name stay.
func (d *payloadDedup) issueAttachments(issue map[string]any) {
	raw, ok := issue["attachments"].([]any)
	if !ok {
		return
	}
	kept := make([]any, 0, len(raw))
	for _, a := range raw {
		if id := attachmentID(a); id != "" {
			if d.attachments[id] {
				continue
			}
			d.attachments[id] = true
		}
		kept = append(kept, a)
	}
	issue["attachments"] = kept
}

// comments returns the section with already-shown comments reduced to an id,
// thread stats and shown_in, and already-shown attachments moved to
// attachment_refs.
func (d *payloadDedup) comments(section string, list []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		id := stringVal(c["id"])
		if first, seen := d.shown[id]; seen && id != "" {
			ref := map[string]any{"id": id, "shown_in": first}
			for _, k := range append([]string{"thread_id"}, threadStatKeys...) {
				if v, ok := c[k]; ok {
					ref[k] = v
				}
			}
			out = append(out, ref)
			continue
		}
		if id != "" {
			d.shown[id] = section
		}
		out = append(out, d.commentAttachments(c))
	}
	return out
}

func (d *payloadDedup) commentAttachments(c map[string]any) map[string]any {
	raw, ok := c["attachments"].([]any)
	if !ok || len(raw) == 0 {
		return c
	}
	c = maps.Clone(c)
	kept := make([]any, 0, len(raw))
	var refs []string
	for _, a := range raw {
		id := attachmentID(a)
		switch {
		case id == "":
			kept = append(kept, a)
		case d.attachments[id]:
			refs = append(refs, id)
		default:
			d.attachments[id] = true
			kept = append(kept, a)
		}
	}
	if len(kept) > 0 {
		c["attachments"] = kept
	} else {
		delete(c, "attachments")
	}
	if len(refs) > 0 {
		c["attachment_refs"] = refs
	}
	return c
}

func attachmentID(a any) string {
	m, ok := a.(map[string]any)
	if !ok {
		return ""
	}
	return stringVal(m["id"])
}
