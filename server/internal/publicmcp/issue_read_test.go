package publicmcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
)

// dedupFixture is an in-memory issue with comments that answers the same
// comment-list modes get_issue uses (roots_only summaries and thread + tail).
type dedupFixture struct {
	attachments []map[string]any            // issue-level list: every file on the issue
	pinned      []map[string]any            // pinned comments returned beside the issue
	comments    []map[string]any            // all comments, chronological
	byComment   map[string][]map[string]any // attachments grouped per comment
	failThreads bool                        // thread reads return 404
	sinceCap    int                         // backend cap on a since read; 0 for none
}

func att(id, name, commentID string) map[string]any {
	var cid any
	if commentID != "" {
		cid = commentID
	}
	return map[string]any{
		"id": id, "filename": name, "comment_id": cid, "content_type": "image/png",
		"url": "/api/attachments/" + id + "/download", "download_url": "/api/attachments/" + id + "/download",
		"markdown_url": "/api/attachments/" + id + "/download", "size_bytes": 1024,
		"issue_id": "iss-1", "workspace_id": "ws-1", "uploader_id": "agent-1", "uploader_type": "agent",
		"created_at": "2026-12-18T08:00:00Z", "chat_message_id": nil, "chat_session_id": nil,
	}
}

func cmt(id, parent, createdAt, content string) map[string]any {
	var p any
	if parent != "" {
		p = parent
	}
	return map[string]any{"id": id, "parent_id": p, "created_at": createdAt, "content": content, "author_type": "agent", "author_id": "agent-1"}
}

func (f *dedupFixture) rootOf(id string) string {
	for _, c := range f.comments {
		if c["id"] == id {
			if p, _ := c["parent_id"].(string); p != "" {
				return f.rootOf(p)
			}
			return id
		}
	}
	return ""
}

func (f *dedupFixture) withAttachments(c map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range c {
		out[k] = v
	}
	list := f.byComment[c["id"].(string)]
	if list == nil {
		list = []map[string]any{}
	}
	out["attachments"] = list
	return out
}

func (f *dedupFixture) handler(t *testing.T, calls *[]recordedCall) http.Handler {
	t.Helper()
	var mu sync.Mutex
	r := chi.NewRouter()
	record := func(req *http.Request) {
		mu.Lock()
		*calls = append(*calls, recordedCall{Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery})
		mu.Unlock()
	}
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	r.Get("/api/workspaces", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, []map[string]any{{"id": "ws-1", "name": "Acme", "slug": "acme", "issue_prefix": "ACM"}})
	})
	r.Get("/api/issues/{id}", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		issue := map[string]any{"id": "iss-1", "identifier": "ACM-53", "title": "Fixture", "attachments": f.attachments}
		if req.URL.Query().Get("include") == "pinned_comments" {
			pinned := []map[string]any{}
			for _, p := range f.pinned {
				pinned = append(pinned, f.withAttachments(p))
			}
			issue["pinned_comments"] = pinned
		}
		writeJSON(w, issue)
	})
	r.Get("/api/issues/{id}/comments", func(w http.ResponseWriter, req *http.Request) {
		record(req)
		q := req.URL.Query()
		out := []map[string]any{}
		switch {
		case q.Get("roots_only") == "true":
			var roots []map[string]any
			for _, c := range f.comments {
				if c["parent_id"] != nil {
					continue
				}
				root := f.withAttachments(c)
				replies, last := 0, c["created_at"].(string)
				for _, d := range f.comments {
					if d["id"] != c["id"] && f.rootOf(d["id"].(string)) == c["id"] {
						replies++
						if s := d["created_at"].(string); s > last {
							last = s
						}
					}
				}
				root["reply_count"], root["last_activity_at"] = replies, last
				roots = append(roots, root)
			}
			// Like the backend: the newest root_limit roots by creation, with
			// a cursor for the rest.
			if limit, _ := strconv.Atoi(q.Get("root_limit")); limit > 0 && len(roots) > limit {
				roots = roots[len(roots)-limit:]
				w.Header().Set(headerNextBefore, "at-"+stringVal(roots[0]["id"]))
				w.Header().Set(headerNextBeforeID, stringVal(roots[0]["id"]))
			}
			out = roots
		case q.Get("since") != "":
			// Comments created after since, oldest first; past the cap the
			// backend keeps the oldest and flags truncation.
			for _, c := range f.comments {
				if c["created_at"].(string) > q.Get("since") {
					out = append(out, f.withAttachments(c))
				}
			}
			if f.sinceCap > 0 && len(out) > f.sinceCap {
				out = out[:f.sinceCap]
				w.Header().Set("X-Comments-Truncated", "true")
			}
		case q.Get("thread") != "" && f.failThreads:
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]string{"error": "thread anchor not found in this issue"})
			return
		case q.Get("thread") != "":
			rootID := f.rootOf(q.Get("thread"))
			var replies []map[string]any
			for _, c := range f.comments {
				if c["id"] == rootID {
					out = append(out, f.withAttachments(c))
				} else if f.rootOf(c["id"].(string)) == rootID {
					replies = append(replies, f.withAttachments(c))
				}
			}
			tail := len(replies)
			if v := q.Get("tail"); v != "" {
				fmt.Sscanf(v, "%d", &tail)
			}
			if tail < len(replies) {
				replies = replies[len(replies)-tail:]
			}
			out = append(out, replies...)
		default:
			t.Errorf("get_issue used an unbounded comment read: %s", req.URL.RawQuery)
		}
		writeJSON(w, out)
	})
	return r
}

// sixFileFixture mirrors a real issue whose eight root comments carry six files
// that the issue-level attachment list repeats, plus a standalone issue file
// and two different files sharing one name.
func sixFileFixture() *dedupFixture {
	f := &dedupFixture{byComment: map[string][]map[string]any{}}
	files := []map[string]any{
		att("a-1", "evidence.md", "r-1"), att("a-2", "before-after.png", "r-1"),
		att("a-3", "replay.png", "r-2"), att("a-4", "compose.png", "r-3"),
		att("a-5", "replay.png", "r-4"), att("a-6", "round3.png", "r-6"),
	}
	for _, a := range files {
		cid := a["comment_id"].(string)
		f.byComment[cid] = append(f.byComment[cid], a)
	}
	f.attachments = append(files, att("a-7", "spec.pdf", ""))
	for i := 1; i <= 8; i++ {
		f.comments = append(f.comments, cmt(fmt.Sprintf("r-%d", i), "", fmt.Sprintf("2026-12-18T09:0%d:00Z", i), fmt.Sprintf("root %d", i)))
	}
	f.pinned = []map[string]any{f.comments[1]} // r-2 is pinned and also a root
	return f
}

func callDedupGetIssue(t *testing.T, f *dedupFixture, args map[string]any) (map[string]any, []recordedCall, string) {
	t.Helper()
	var calls []recordedCall
	svc := New(Config{Backend: f.handler(t, &calls), AppURL: "https://multica.ai"})
	pat := middleware.PATAuth{UserID: "user-1", TokenPrefix: "mul_test1234", Scopes: []string{auth.PATScopeMCPRead}}
	if args == nil {
		args = map[string]any{}
	}
	args["issue"] = "ACM-53"
	rec := postMCP(t, svc, "/w/acme/mcp", pat, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": toolGetIssue, "arguments": args},
	})
	payload, isErr := decodeToolPayload(t, rec)
	if isErr {
		t.Fatalf("get_issue error: %v", payload)
	}
	raw, _ := json.Marshal(payload)
	return payload, calls, string(raw)
}

// fullAttachmentRecords counts every object that looks like a full attachment
// record (id + filename) anywhere in the payload, keyed by id.
func fullAttachmentRecords(v any, counts map[string]int) {
	switch x := v.(type) {
	case map[string]any:
		if id, ok := x["id"].(string); ok {
			if _, ok := x["filename"]; ok {
				counts[id]++
			}
		}
		for _, child := range x {
			fullAttachmentRecords(child, counts)
		}
	case []any:
		for _, child := range x {
			fullAttachmentRecords(child, counts)
		}
	}
}

func ids(list any) []string {
	var out []string
	items, _ := list.([]any)
	for _, item := range items {
		out = append(out, item.(map[string]any)["id"].(string))
	}
	return out
}

func commentByID(list any, id string) map[string]any {
	items, _ := list.([]any)
	for _, item := range items {
		if m := item.(map[string]any); m["id"] == id {
			return m
		}
	}
	return nil
}

func TestGetIssueReturnsEachAttachmentOnce(t *testing.T) {
	f := sixFileFixture()
	payload, _, _ := callDedupGetIssue(t, f, nil)

	counts := map[string]int{}
	fullAttachmentRecords(payload, counts)
	for _, id := range []string{"a-1", "a-2", "a-3", "a-4", "a-5", "a-6", "a-7"} {
		if counts[id] != 1 {
			t.Errorf("attachment %s full records = %d, want 1 (counts %v)", id, counts[id], counts)
		}
	}
	// Same-name files are different files: both stay.
	issueAtts := payload["issue"].(map[string]any)["attachments"].([]any)
	if len(issueAtts) != 7 {
		t.Fatalf("issue.attachments = %d records, want all 7 incl. standalone a-7", len(issueAtts))
	}
	// Comments keep their association as compact references.
	threads := payload["comment_threads"]
	r1 := commentByID(threads, "r-1")
	if refs := fmt.Sprint(r1["attachment_refs"]); refs != "[a-1 a-2]" {
		t.Errorf("r-1 attachment_refs = %s, want [a-1 a-2]", refs)
	}
	// r-2 is pinned. Pins page on their own, so both copies keep their body
	// and reference the file instead of repeating it.
	pinned := payload["pinned_comments"].([]any)[0].(map[string]any)
	if pinned["content"] != "root 2" || fmt.Sprint(pinned["attachment_refs"]) != "[a-3]" {
		t.Errorf("pinned r-2 = %v, want full content with attachment_refs [a-3]", pinned)
	}
	if r2 := commentByID(threads, "r-2"); r2["content"] != "root 2" || fmt.Sprint(r2["attachment_refs"]) != "[a-3]" {
		t.Errorf("thread summary r-2 = %v, want its body with attachment_refs [a-3]", r2)
	}
	// A root latest_comments shows keeps its summary: the latest list can be
	// trimmed to fit, and a summary must not point at a trimmed comment.
	if r6 := commentByID(threads, "r-6"); r6["content"] != "root 6" || r6["reply_count"] == nil {
		t.Errorf("thread summary r-6 = %v, want its body and thread stats", r6)
	}
	if fmt.Sprint(commentByID(payload["latest_comments"], "r-6")["attachment_refs"]) != "[a-6]" {
		t.Errorf("latest r-6 lost its file reference: %v", commentByID(payload["latest_comments"], "r-6"))
	}
	if len(ids(threads)) != 8 {
		t.Errorf("thread index lost roots: %v", ids(threads))
	}
}

func TestGetIssueWithoutCommentsKeepsIssueAttachments(t *testing.T) {
	f := sixFileFixture()
	payload, calls, _ := callDedupGetIssue(t, f, map[string]any{"include_comments": false})
	if n := len(payload["issue"].(map[string]any)["attachments"].([]any)); n != 7 {
		t.Fatalf("include_comments=false issue.attachments = %d, want 7", n)
	}
	for _, c := range calls {
		if strings.HasSuffix(c.Path, "/comments") {
			t.Fatalf("include_comments=false read comments: %v", c)
		}
	}
	if _, ok := payload["latest_comments"]; ok {
		t.Fatalf("include_comments=false returned latest_comments")
	}
}

func replyFixture() *dedupFixture {
	f := &dedupFixture{byComment: map[string][]map[string]any{}}
	f.comments = []map[string]any{
		cmt("old-root", "", "2026-12-01T00:00:00Z", "old root"),
		cmt("r-b", "", "2026-12-10T00:00:00Z", "newer root"),
		cmt("r-c", "", "2026-12-11T00:00:00Z", "quiet root"),
		cmt("old-reply-1", "old-root", "2026-12-12T00:00:00Z", "first reply"),
		cmt("old-reply-2", "old-reply-1", "2026-12-13T00:00:00Z", "nested reply"),
	}
	f.byComment["old-reply-2"] = []map[string]any{att("a-9", "log.txt", "old-reply-2")}
	f.attachments = []map[string]any{att("a-9", "log.txt", "old-reply-2")}
	return f
}

func TestGetIssueDefaultsToLatestThreeCommentsAcrossRootsAndReplies(t *testing.T) {
	f := replyFixture()
	payload, calls, _ := callDedupGetIssue(t, f, nil)
	latest := payload["latest_comments"]
	if got := fmt.Sprint(ids(latest)); got != "[r-c old-reply-1 old-reply-2]" {
		t.Fatalf("latest_comments = %s, want [r-c old-reply-1 old-reply-2]", got)
	}
	// The active old root is reachable: every latest comment names its thread.
	if th := commentByID(latest, "old-reply-2")["thread_id"]; th != "old-root" {
		t.Errorf("old-reply-2 thread_id = %v, want old-root", th)
	}
	if th := commentByID(latest, "r-c")["thread_id"]; th != "r-c" {
		t.Errorf("r-c thread_id = %v, want r-c", th)
	}
	if fmt.Sprint(commentByID(latest, "old-reply-2")["attachment_refs"]) != "[a-9]" {
		t.Errorf("reply attachment not referenced: %v", commentByID(latest, "old-reply-2"))
	}
	// Discovery keeps every root, including ones outside the latest window.
	if got := fmt.Sprint(ids(payload["comment_threads"])); got != "[old-root r-b r-c]" {
		t.Errorf("comment_threads = %s, want all roots", got)
	}
	// Reply-free roots need no extra read; threads are read with a bounded tail.
	threadReads := 0
	for _, c := range calls {
		q, _ := url.ParseQuery(c.Query)
		if q.Get("thread") != "" {
			threadReads++
			if q.Get("tail") != "3" {
				t.Errorf("thread read without bounded tail: %s", c.Query)
			}
		}
	}
	if threadReads != 1 {
		t.Errorf("thread reads = %d, want 1 (only old-root has replies)", threadReads)
	}
}

func TestGetIssueLatestCommentsHonoursExplicitLimitAndEmptyIssue(t *testing.T) {
	payload, _, _ := callDedupGetIssue(t, replyFixture(), map[string]any{"comment_limit": 4})
	if got := fmt.Sprint(ids(payload["latest_comments"])); got != "[r-b r-c old-reply-1 old-reply-2]" {
		t.Fatalf("comment_limit=4 latest_comments = %s", got)
	}
	empty := &dedupFixture{byComment: map[string][]map[string]any{}}
	payload, _, raw := callDedupGetIssue(t, empty, nil)
	if !strings.Contains(raw, `"latest_comments":[]`) || !strings.Contains(raw, `"comment_threads":[]`) {
		t.Fatalf("empty issue payload = %s, want empty latest_comments and comment_threads", raw)
	}
	_ = payload
}

func TestGetIssueLatestCommentsBreaksTimestampTiesByID(t *testing.T) {
	f := &dedupFixture{byComment: map[string][]map[string]any{}}
	for _, id := range []string{"t-4", "t-2", "t-3", "t-1"} {
		f.comments = append(f.comments, cmt(id, "", "2026-12-18T09:00:00Z", id))
	}
	payload, _, _ := callDedupGetIssue(t, f, nil)
	if got := fmt.Sprint(ids(payload["latest_comments"])); got != "[t-2 t-3 t-4]" {
		t.Fatalf("tied latest_comments = %s, want [t-2 t-3 t-4]", got)
	}
}

func TestGetIssueExpandedThreadKeepsLimitAndDedupsAttachments(t *testing.T) {
	f := replyFixture()
	payload, calls, _ := callDedupGetIssue(t, f, map[string]any{"thread_id": "old-root"})
	if got := fmt.Sprint(ids(payload["comments"])); got != "[old-root old-reply-1 old-reply-2]" {
		t.Fatalf("expanded thread = %s", got)
	}
	counts := map[string]int{}
	fullAttachmentRecords(payload, counts)
	if counts["a-9"] != 1 {
		t.Errorf("a-9 full records = %d, want 1", counts["a-9"])
	}
	for _, c := range calls {
		if q, _ := url.ParseQuery(c.Query); q.Get("thread") != "" && q.Get("tail") != "20" {
			t.Errorf("thread expansion default tail = %s, want 20", q.Get("tail"))
		}
	}
	if _, ok := payload["latest_comments"]; ok {
		t.Errorf("thread expansion also returned latest_comments")
	}
}

func TestGetIssueFallsBackWhenAThreadReadFails(t *testing.T) {
	f := replyFixture()
	f.failThreads = true
	payload, _, _ := callDedupGetIssue(t, f, nil)
	if payload["latest_comments_partial"] != true {
		t.Fatalf("latest_comments_partial = %v, want true", payload["latest_comments_partial"])
	}
	if got := fmt.Sprint(ids(payload["latest_comments"])); got != "[old-root r-b r-c]" {
		t.Fatalf("fallback latest_comments = %s, want root summaries [old-root r-b r-c]", got)
	}
	if _, ok := payload["issue"]; !ok {
		t.Fatalf("issue missing after a failed thread read")
	}
	ok, _, _ := callDedupGetIssue(t, replyFixture(), nil)
	if _, set := ok["latest_comments_partial"]; set {
		t.Fatalf("latest_comments_partial set on a complete read")
	}
}

func TestGetIssueLatestCommentsReadsThreadsTiedAtTheBoundary(t *testing.T) {
	f := &dedupFixture{byComment: map[string][]map[string]any{}}
	f.comments = []map[string]any{
		cmt("r-1", "", "2026-12-18T08:00:00Z", "old root"),
		cmt("t-a", "", "2026-12-18T09:00:00Z", "a"),
		cmt("t-b", "", "2026-12-18T09:00:00Z", "b"),
		cmt("t-c", "", "2026-12-18T09:00:00Z", "c"),
		cmt("z-9", "r-1", "2026-12-18T09:00:00Z", "tied reply in the old root"),
	}
	payload, _, _ := callDedupGetIssue(t, f, nil)
	if got := fmt.Sprint(ids(payload["latest_comments"])); got != "[t-b t-c z-9]" {
		t.Fatalf("latest_comments = %s, want [t-b t-c z-9] (z-9 is tied and has the largest id)", got)
	}
	if _, set := payload["latest_comments_partial"]; set {
		t.Fatalf("latest_comments_partial set on a complete read")
	}
}

func TestGetIssueLatestCommentsCapsTiedThreadReads(t *testing.T) {
	f := &dedupFixture{byComment: map[string][]map[string]any{}}
	for i := 1; i <= 8; i++ {
		root := fmt.Sprintf("r-%d", i)
		f.comments = append(f.comments,
			cmt(root, "", "2026-12-18T08:00:00Z", root),
			cmt("x-"+root, root, "2026-12-18T09:00:00Z", "reply"))
	}
	payload, calls, _ := callDedupGetIssue(t, f, nil)
	threadReads := 0
	for _, c := range calls {
		if q, _ := url.ParseQuery(c.Query); q.Get("thread") != "" {
			threadReads++
		}
	}
	if threadReads != 6 {
		t.Errorf("thread reads = %d, want the 2x limit cap of 6", threadReads)
	}
	if payload["latest_comments_partial"] != true {
		t.Errorf("latest_comments_partial = %v, want true when tied threads are left unread", payload["latest_comments_partial"])
	}
}

// A file issue.attachments does not list in this result stays in full on the
// comment: a reference must never point at a record the reader cannot see,
// such as on a cursor page, whose issue carries no attachments.
func TestGetIssueKeepsFilesTheIssueListDoesNotShow(t *testing.T) {
	f := sixFileFixture()
	f.byComment["r-8"] = []map[string]any{att("a-8", "late.png", "r-8")}
	payload, _, _ := callDedupGetIssue(t, f, nil)
	r8 := commentByID(payload["latest_comments"], "r-8")
	if atts, _ := r8["attachments"].([]any); len(atts) != 1 || r8["attachment_refs"] != nil {
		t.Errorf("r-8 = %v, want a-8 in full and no reference", r8)
	}

	issue := map[string]any{"id": "iss-1", "attachments": []any{map[string]any{"id": "a-1", "filename": "x"}}}
	listed := issueAttachmentIDs(pickFields(issue, "id", "identifier", "title", "url"))
	c := map[string]any{"id": "r-1", "attachments": []any{map[string]any{"id": "a-1", "filename": "x"}}}
	referenceAttachments(c, listed)
	if c["attachment_refs"] != nil || len(c["attachments"].([]any)) != 1 {
		t.Errorf("cursor-page comment = %v, want its file in full", c)
	}
}

func sinceReads(calls []recordedCall) []string {
	var out []string
	for _, c := range calls {
		if q, _ := url.ParseQuery(c.Query); q.Get("since") != "" {
			out = append(out, q.Get("since"))
		}
	}
	return out
}

func rootsReads(calls []recordedCall) []string {
	var out []string
	for _, c := range calls {
		if q, _ := url.ParseQuery(c.Query); q.Get("roots_only") == "true" {
			out = append(out, "root_limit="+q.Get("root_limit"))
		}
	}
	return out
}

func manyRoots(n int) *dedupFixture {
	f := &dedupFixture{byComment: map[string][]map[string]any{}}
	for i := 1; i <= n; i++ {
		f.comments = append(f.comments, cmt(fmt.Sprintf("r-%03d", i), "", fmt.Sprintf("2026-12-18T09:%02d:%02dZ", i/60, i%60), fmt.Sprintf("root %d", i)))
	}
	return f
}

func TestGetIssueLatestCommentsSeeRepliesBeyondTheRootWindow(t *testing.T) {
	f := manyRoots(129)
	f.comments = append(f.comments, cmt("z-999", "r-001", "2026-12-19T00:00:00Z", "newest reply on the oldest root"))
	payload, calls, _ := callDedupGetIssue(t, f, nil)
	if got := fmt.Sprint(ids(payload["latest_comments"])); got != "[r-128 r-129 z-999]" {
		t.Fatalf("latest_comments = %s, want [r-128 r-129 z-999]", got)
	}
	if reads := fmt.Sprint(rootsReads(calls)); reads != "[root_limit=128]" {
		t.Errorf("roots reads = %s, want only the 128-root window", reads)
	}
	if since := sinceReads(calls); fmt.Sprint(since) != "[2026-12-18T09:02:06Z]" {
		t.Errorf("since reads = %v, want one read from the oldest latest comment less a second", since)
	}
	if th := commentByID(payload["latest_comments"], "z-999")["thread_id"]; th != "r-001" {
		t.Errorf("z-999 thread_id = %v, want r-001", th)
	}
	if n := len(ids(payload["comment_threads"])); n != 128 || payload["next_cursor"] == nil {
		t.Errorf("comment_threads = %d with next_cursor %v, want the 128-root page and a cursor", n, payload["next_cursor"])
	}
	if _, set := payload["latest_comments_partial"]; set {
		t.Errorf("latest_comments_partial set on a complete read")
	}
}

func TestGetIssueLatestCommentsReadRootsOnceWithinTheWindow(t *testing.T) {
	_, calls, _ := callDedupGetIssue(t, replyFixture(), nil)
	if reads := fmt.Sprint(rootsReads(calls)); reads != "[root_limit=128]" || len(sinceReads(calls)) != 0 {
		t.Errorf("roots reads = %s, since reads = %v; want only the window", reads, sinceReads(calls))
	}
}

func TestGetIssueLatestCommentsFlagATruncatedSinceRead(t *testing.T) {
	f := manyRoots(140)
	f.sinceCap = 1
	payload, _, _ := callDedupGetIssue(t, f, nil)
	if payload["latest_comments_partial"] != true {
		t.Errorf("latest_comments_partial = %v, want true when the backend cut the since read", payload["latest_comments_partial"])
	}
}

func TestGetIssueLatestCommentsFitTheResultBudget(t *testing.T) {
	f := manyRoots(60)
	for i, c := range f.comments {
		c["content"] = strings.Repeat("é", 200)
		cid := c["id"].(string)
		for j := 0; j < 3; j++ {
			f.byComment[cid] = append(f.byComment[cid], att(fmt.Sprintf("u-%d-%d", i, j), "unlisted.png", cid))
		}
	}
	payload, _, raw := callDedupGetIssue(t, f, map[string]any{"comment_limit": 50})
	if len(raw) > maxToolResultBytes {
		t.Fatalf("result = %d bytes, over the %d-byte limit", len(raw), maxToolResultBytes)
	}
	kept := len(ids(payload["latest_comments"]))
	omitted := intVal(payload["latest_comments_omitted"])
	if kept == 0 || kept+omitted != 50 || omitted == 0 {
		t.Errorf("latest_comments kept %d, omitted %d; want some kept and kept+omitted = 50", kept, omitted)
	}
	if got := ids(payload["latest_comments"]); len(got) > 0 && got[len(got)-1] != "r-060" {
		t.Errorf("newest latest comment = %s, want r-060 kept", got[len(got)-1])
	}
	if payload["next_cursor"] == nil || len(ids(payload["comment_threads"])) == 0 {
		t.Fatalf("comment_threads = %d with next_cursor %v, want a page and a cursor", len(ids(payload["comment_threads"])), payload["next_cursor"])
	}
	// The cursor continues the thread summaries; latest_comments is first-page
	// only, and the page's comments keep unlisted files in full.
	next, _, raw := callDedupGetIssue(t, f, map[string]any{"cursor": payload["next_cursor"]})
	if len(raw) > maxToolResultBytes || len(ids(next["comment_threads"])) == 0 || next["latest_comments"] != nil {
		t.Errorf("cursor page = %d bytes, %d summaries, latest %v", len(raw), len(ids(next["comment_threads"])), next["latest_comments"])
	}
	if !strings.Contains(raw, `"filename"`) || strings.Contains(raw, "attachment_refs") {
		t.Errorf("cursor page should carry files in full with no references")
	}
}
