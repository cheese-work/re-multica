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

// latestListCaps bound the room latest_comments takes on the first page at
// each fit level, so the thread summaries still show beside it.
var latestListCaps = []int{maxToolResultBytes / 3, maxToolResultBytes / 6}

// threadStatKeys are the per-thread fields a roots_only summary carries;
// latest_comments entries drop them.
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
func (s *Service) latestComments(ctx context.Context, cc *callContext, ws workspaceSummary, issueID string, roots []map[string]any, limit int) (_ []map[string]any, partial bool) {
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
	return rankLatest(candidates, limit), partial
}

// addRepliesBeyondWindow covers the roots outside the page's root window,
// which holds the newest roots by creation: an older root can hold a newer
// reply. Any such reply is newer than the oldest of latest, so one bounded
// read of the comments created since then (less a second, as public
// timestamps drop subseconds and ties must be seen) finds it. A failed or
// backend-truncated read reports partial.
func (s *Service) addRepliesBeyondWindow(ctx context.Context, cc *callContext, ws workspaceSummary, issueID string, latest []map[string]any, limit int) ([]map[string]any, bool) {
	if len(latest) == 0 {
		return latest, false
	}
	params := url.Values{}
	params.Set("compact", "true")
	params.Set("summary", "true")
	params.Set("since", parseTime(latest[0]["created_at"]).Add(-time.Second).UTC().Format(time.RFC3339))
	var recent []map[string]any
	header, err := s.invokeJSONHeader(ctx, cc, http.MethodGet, "/api/issues/"+url.PathEscape(issueID)+"/comments?"+params.Encode(), ws.ID, nil, nil, &recent)
	if err != nil {
		return latest, true
	}
	for _, c := range recent {
		// A reply's parent anchors its thread; thread_id accepts it.
		if p := stringVal(c["parent_id"]); p != "" {
			c["thread_id"] = p
		}
	}
	return rankLatest(append(append([]map[string]any(nil), latest...), recent...), limit), header.Get("X-Comments-Truncated") == "true"
}

// rankLatest returns the newest limit candidates, one per id, chronological,
// each with a thread_id and without thread stats.
func rankLatest(candidates []map[string]any, limit int) []map[string]any {
	sort.SliceStable(candidates, func(i, j int) bool {
		return newerThan(candidates[i], candidates[j], "created_at")
	})
	seen := map[string]bool{}
	var kept []map[string]any
	for _, c := range candidates {
		if id := stringVal(c["id"]); !seen[id] && len(kept) < limit {
			seen[id] = true
			kept = append(kept, c)
		}
	}
	out := make([]map[string]any, 0, len(kept))
	for i := len(kept) - 1; i >= 0; i-- {
		c := maps.Clone(kept[i])
		if _, ok := c["thread_id"]; !ok {
			c["thread_id"] = c["id"]
		}
		for _, k := range threadStatKeys {
			delete(c, k)
		}
		out = append(out, c)
	}
	return out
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

func attachmentID(a any) string {
	m, ok := a.(map[string]any)
	if !ok {
		return ""
	}
	return stringVal(m["id"])
}
