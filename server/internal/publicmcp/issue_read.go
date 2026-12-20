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

const defaultLatestComments = 3

// threadStatKeys are the per-thread fields a roots_only summary carries. A
// thread summary keeps them when its body is shown in latest_comments.
var threadStatKeys = []string{
	"reply_count", "last_activity_at", "thread_resolved", "resolution_id",
	"resolution_content", "resolution_content_truncated", "folded_count",
}

// latestComments returns the newest limit comments across the given thread
// roots and their replies, chronological, each tagged with the root id to pass
// as thread_id. A comment's thread has last_activity_at >= its created_at, so
// only the limit most recently active threads, plus threads tied with the
// limit-th on that timestamp, can hold one. Reply-free roots come straight
// from the summaries; others are read with a bounded tail, at most 2*limit
// reads. A failed or capped thread read falls back to its root summary and
// reports partial instead of failing the whole issue read.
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

// issueAttachmentIDs drops repeated ids from issue.attachments and returns the
// ids it lists. Distinct files sharing a name stay.
func issueAttachmentIDs(issue map[string]any) map[string]bool {
	ids := map[string]bool{}
	raw, ok := issue["attachments"].([]any)
	if !ok {
		return ids
	}
	kept := make([]any, 0, len(raw))
	for _, a := range raw {
		if id := attachmentID(a); id != "" {
			if ids[id] {
				continue
			}
			ids[id] = true
		}
		kept = append(kept, a)
	}
	issue["attachments"] = kept
	return ids
}

// referenceAttachments moves the comment's attachments that issue.attachments
// already lists in full to attachment_refs, in place. Only issue.attachments
// is referenced: it is always on the first page (or read with content_of when
// left out), while a paged comment list may drop the comment holding a copy.
func referenceAttachments(c map[string]any, listed map[string]bool) {
	raw, ok := c["attachments"].([]any)
	if !ok || len(raw) == 0 || len(listed) == 0 {
		return
	}
	kept := make([]any, 0, len(raw))
	var refs []string
	for _, a := range raw {
		if id := attachmentID(a); id != "" && listed[id] {
			refs = append(refs, id)
		} else {
			kept = append(kept, a)
		}
	}
	if len(refs) == 0 {
		return
	}
	if len(kept) > 0 {
		c["attachments"] = kept
	} else {
		delete(c, "attachments")
	}
	c["attachment_refs"] = refs
}

// summariesShownIn reduces each thread summary whose root latest_comments
// already shows to its id, thread stats and shown_in.
func summariesShownIn(threads, latest []map[string]any) []map[string]any {
	shown := map[string]bool{}
	for _, c := range latest {
		shown[stringVal(c["id"])] = true
	}
	out := make([]map[string]any, 0, len(threads))
	for _, c := range threads {
		id := stringVal(c["id"])
		if !shown[id] {
			out = append(out, c)
			continue
		}
		ref := map[string]any{"id": id, "shown_in": "latest_comments"}
		for _, k := range threadStatKeys {
			if v, ok := c[k]; ok {
				ref[k] = v
			}
		}
		out = append(out, ref)
	}
	return out
}

func attachmentID(a any) string {
	m, ok := a.(map[string]any)
	if !ok {
		return ""
	}
	return stringVal(m["id"])
}
