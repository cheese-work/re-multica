package tooloutput

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

const fakeToken = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"

func decode(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func quoted(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func handleIn(t *testing.T, preview string) string {
	t.Helper()
	_, rest, ok := strings.Cut(preview, "tool-output read ")
	if !ok {
		t.Fatalf("preview has no read handle: %q", preview)
	}
	handle, _, _ := strings.Cut(rest, " ")
	return handle
}

// Bash-shaped output keeps its shape; the long stream is redacted, saved
// privately and replaced by its two ends.
func TestBoundSpoolsLongStreams(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tool-output")
	long := "FIRST " + fakeToken + "\n" + strings.Repeat("界", 12000) + "\nLAST"
	got, changed := Bound(dir, "success", decode(t, `{"stdout":`+quoted(t, long)+`,"stderr":"warn","interrupted":false}`))
	if !changed {
		t.Fatal("long stdout was not bounded")
	}
	m := got.(map[string]any)
	preview := m["stdout"].(string)
	if m["stderr"] != "warn" || m["interrupted"] != false {
		t.Fatalf("other fields changed: %v", m)
	}
	if n := utf8.RuneCountInString(preview); n > 3600 || !strings.Contains(preview, "FIRST ") || !strings.Contains(preview, "LAST") || !strings.Contains(preview, "Status: success") {
		t.Fatalf("preview (%d chars): %q", n, preview)
	}
	if strings.Contains(preview, fakeToken) {
		t.Fatal("preview holds the secret")
	}

	handle := handleIn(t, preview)
	info, err := os.Stat(filepath.Join(dir, handle))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("spool file: %v, %v", info, err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, handle))
	if err != nil || strings.Contains(string(saved), fakeToken) || !strings.Contains(string(saved), "[REDACTED GITHUB TOKEN]") {
		t.Fatalf("spool file is not redacted: %v", err)
	}
	text, total, err := Read(dir, handle, 0, 6)
	if err != nil || text != "FIRST " || total != utf8.RuneCountInString(string(saved)) {
		t.Fatalf("read = %q, %d, %v", text, total, err)
	}
	if text, _, err = Read(dir, handle, total-4, 100); err != nil || text != "LAST" {
		t.Fatalf("read tail = %q, %v", text, err)
	}
	if text, _, err = Read(dir, handle, 0, 1<<20); err != nil || utf8.RuneCountInString(text) != MaxReadRunes {
		t.Fatalf("one read returned %d chars, %v", utf8.RuneCountInString(text), err)
	}

	// Another task has its own directory, and a handle never names a path.
	for _, bad := range []struct{ dir, handle string }{
		{filepath.Join(t.TempDir(), "tool-output"), handle},
		{dir, "../tool-output/" + handle},
		{"", handle},
	} {
		if text, _, err := Read(bad.dir, bad.handle, 0, 10); err == nil {
			t.Fatalf("Read(%q, %q) returned %q", bad.dir, bad.handle, text)
		}
	}
}

func TestBoundLeavesShortOutputAlone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tool-output")
	raw := `{"stdout":` + quoted(t, strings.Repeat("a", Threshold)) + `,"stderr":""}`
	if _, changed := Bound(dir, "success", decode(t, raw)); changed {
		t.Fatal("output at the threshold changed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("nothing should be spooled")
	}
}

// MCP content blocks count as one response; binary blocks pass through.
func TestBoundMergesLongContentBlocks(t *testing.T) {
	dir := t.TempDir()
	half := quoted(t, strings.Repeat("a", 6000))
	image := `{"type":"image","data":` + quoted(t, strings.Repeat("A", 20000)) + `,"mimeType":"image/png"}`
	got, changed := Bound(dir, "success", decode(t, `[{"type":"text","text":`+half+`},`+image+`,{"type":"resource","resource":{"uri":"x","text":`+half+`}}]`))
	blocks, ok := got.([]any)
	if !changed || !ok || len(blocks) != 3 {
		t.Fatalf("blocks = %v, changed %v", len(blocks), changed)
	}
	if text := blocks[0].(map[string]any)["text"].(string); len(text) > 3600 || handleIn(t, text) == "" {
		t.Fatalf("text block: %d bytes", len(text))
	}
	if data := blocks[1].(map[string]any)["data"].(string); len(data) != 20000 {
		t.Fatal("image data changed")
	}
}

func TestBoundMCPResponse(t *testing.T) {
	dir := t.TempDir()
	long := quoted(t, "token "+fakeToken+" "+strings.Repeat("r", 11000))
	body := []byte(`{"jsonrpc":"2.0","id":9007199254740993,"result":{"isError":true,"content":[{"type":"text","text":` + long + `}],"structuredContent":{"rows":` + long + `}}}`)
	got, changed := BoundMCPResponse(dir, body)
	if !changed || len(got) > 4000 || strings.Contains(string(got), fakeToken) {
		t.Fatalf("changed=%v bytes=%d", changed, len(got))
	}
	for _, want := range []string{`"id":9007199254740993`, `"isError":true`, "Status: error"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("response lacks %s: %s", want, got[:200])
		}
	}
	if strings.Contains(string(got), "structuredContent") {
		t.Error("the unbounded structured copy was delivered")
	}
	for _, untouched := range []string{`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`, `{"jsonrpc":"2.0","id":1,"error":{"code":1,"message":"no"}}`, `not json`} {
		if got, changed := BoundMCPResponse(dir, []byte(untouched)); changed || string(got) != untouched {
			t.Errorf("changed %s into %s", untouched, got)
		}
	}
}

// The threshold covers the whole response: two medium streams are bounded
// together, and a short stream beside a long one is still redacted.
func TestBoundMeasuresAllTextTogether(t *testing.T) {
	dir := t.TempDir()
	got, changed := Bound(dir, "success", map[string]any{"stdout": strings.Repeat("o", 6000), "stderr": strings.Repeat("e", 6000)})
	if !changed {
		t.Fatal("12,000 characters over two streams were delivered whole")
	}
	for _, key := range []string{"stdout", "stderr"} {
		if text := got.(map[string]any)[key].(string); len(text) > 3600 || handleIn(t, text) == "" {
			t.Errorf("%s: %d bytes", key, len(text))
		}
	}
	got, changed = Bound(dir, "success", map[string]any{"stdout": strings.Repeat("o", 11000), "stderr": "warn " + fakeToken})
	if stderr := got.(map[string]any)["stderr"]; !changed || stderr != "warn [REDACTED GITHUB TOKEN]" {
		t.Fatalf("stderr = %q", stderr)
	}
}

func TestBoundReachesBackgroundTaskOutput(t *testing.T) {
	long := strings.Repeat("a", 20000)
	got, changed := Bound(t.TempDir(), "success", decode(t, `{"retrieval_status":"success","task":{"task_id":"b1","task_type":"local_bash","status":"completed","description":"build","output":"`+long+`","exitCode":0}}`))
	if !changed {
		t.Fatal("the nested output was delivered whole")
	}
	task := got.(map[string]any)["task"].(map[string]any)
	if text := task["output"].(string); len(text) > 3600 || handleIn(t, text) == "" || task["task_id"] != "b1" || task["exitCode"] != float64(0) {
		t.Fatalf("task = %.300v", task)
	}
}

// Text is cut out of the middle of the whole response, so every block that is
// still shown keeps its place, its kind and its other fields.
func TestBoundKeepsBlocksInPlace(t *testing.T) {
	dir := t.TempDir()
	a, b := quoted(t, "A-START"+strings.Repeat("a", 6000)), quoted(t, strings.Repeat("b", 6000)+"B-END")
	got, _ := Bound(dir, "success", decode(t, `[{"type":"image","data":"1"},{"type":"text","text":`+a+`,"annotations":{"priority":1}},{"type":"image","data":"2"},
		{"type":"text","text":"only in the middle"},{"type":"image","data":"3"},{"type":"resource","resource":{"uri":"file:///b.log","mimeType":"text/plain","text":`+b+`}}]`))
	blocks := got.([]any)
	var order []string
	for _, block := range blocks {
		m := block.(map[string]any)
		data, _ := m["data"].(string)
		order = append(order, m["type"].(string)+data)
	}
	if strings.Join(order, " ") != "image1 text image2 image3 resource" {
		t.Fatalf("order = %v", order)
	}
	first := blocks[1].(map[string]any)
	if text := first["text"].(string); !strings.Contains(text, "A-START") || strings.Contains(text, "B-END") || first["annotations"] == nil {
		t.Errorf("first text = %.200q, annotations %v", text, first["annotations"])
	}
	resource := blocks[4].(map[string]any)["resource"].(map[string]any)
	if text := resource["text"].(string); !strings.HasSuffix(text, "B-END") || resource["uri"] != "file:///b.log" || resource["mimeType"] != "text/plain" {
		t.Errorf("resource = %.200v", resource)
	}
	if n := textRunes(got); n > 3600 {
		t.Errorf("delivered %d characters", n)
	}
	whole, _, err := Read(dir, handleIn(t, first["text"].(string)), 5000, MaxReadRunes)
	if err != nil || !strings.Contains(whole, "only in the middle\n[resource file:///b.log text/plain]\nbbb") {
		t.Errorf("the saved text does not name the parts: %v", err)
	}
}

// The bound covers the whole response, however many blocks it has.
func TestBoundCoversManySmallBlocks(t *testing.T) {
	var blocks []any
	for range 200 {
		blocks = append(blocks, map[string]any{"type": "text", "text": strings.Repeat("s", 500)})
	}
	got, changed := Bound(t.TempDir(), "success", blocks)
	if n := textRunes(got); !changed || n > 3600 {
		t.Fatalf("delivered %d characters", n)
	}
}

// A secret that only shows when the blocks are read together is not kept.
func TestBoundRedactsAcrossBlocks(t *testing.T) {
	got, _ := Bound(t.TempDir(), "success", []any{
		map[string]any{"type": "text", "text": "PASSWORD="},
		map[string]any{"type": "text", "text": "hunter2hunter2hunter2"},
		map[string]any{"type": "text", "text": strings.Repeat("x", 12000)},
	})
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "hunter2") {
		t.Fatalf("delivered %.400s", raw)
	}
}

// Grep in files_with_matches mode answers with a list of names and no content.
func TestBoundCountsFileNames(t *testing.T) {
	var names []any
	for i := range 400 {
		names = append(names, fmt.Sprintf("src/a_long_enough_file_name_%d.go", i))
	}
	dir := t.TempDir()
	got, changed := Bound(dir, "success", map[string]any{"mode": "files_with_matches", "filenames": names, "numFiles": 400})
	if !changed {
		t.Fatal("13,000 characters of file names were delivered whole")
	}
	kept := got.(map[string]any)["filenames"].([]any)
	first, _ := kept[0].(string)
	last, _ := kept[len(kept)-1].(string)
	if n := textRunes(kept); n > 3600 || !strings.HasSuffix(first, names[0].(string)) || last != names[399] {
		t.Fatalf("%d characters, first %q, last %q", n, first, last)
	}
	if text, _, err := Read(dir, handleIn(t, first), 0, 100); err != nil || !strings.HasPrefix(text, "src/a_long_enough_file_name_0.go\nsrc/") {
		t.Fatalf("saved %q, %v", text, err)
	}
}

// A client refuses a result without structuredContent from a tool that
// declares an output schema, so the schema goes when the copy can be cut.
func TestBoundMCPResponseDropsOutputSchemas(t *testing.T) {
	got, changed := BoundMCPResponse(t.TempDir(), []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a","inputSchema":{"type":"object"},"outputSchema":{"type":"object"}},{"name":"b"}],"nextCursor":"n"}}`))
	if want := `{"id":1,"jsonrpc":"2.0","result":{"nextCursor":"n","tools":[{"inputSchema":{"type":"object"},"name":"a"},{"name":"b"}]}}`; !changed || string(got) != want {
		t.Fatalf("got %s", got)
	}
	plain := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"b"}]}}`
	if got, changed := BoundMCPResponse(t.TempDir(), []byte(plain)); changed || string(got) != plain {
		t.Fatalf("changed into %s", got)
	}
}

// A call that ends after the task's cleanup must not bring its directory back.
func TestSaveNeedsTheTaskDirectory(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "removed-task")
	got, _ := Bound(filepath.Join(gone, "tool-output"), "success", strings.Repeat("x", 20000))
	if text := got.(string); !strings.Contains(text, "could not be saved") {
		t.Fatalf("preview = %.200q", text)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatal("the task directory was recreated")
	}
}

// The connected apps gateway answers a JSON-RPC batch with an array. Each
// result in it is bounded on its own, and the array keeps its shape.
func TestBoundMCPResponseBoundsBatches(t *testing.T) {
	long := quoted(t, fakeToken+" "+strings.Repeat("r", 11000))
	short := `{"id":2,"jsonrpc":"2.0","result":{"content":[{"text":"ok","type":"text"}]}}`
	failed := `{"error":{"code":1,"message":"no"},"id":3,"jsonrpc":"2.0"}`
	got, changed := BoundMCPResponse(t.TempDir(), []byte(`[{"jsonrpc":"2.0","id":9007199254740993,"result":{"isError":true,"content":[{"type":"text","text":`+long+`}]}},`+short+`,`+failed+`]`))
	if !changed || len(got) > 4000 || strings.Contains(string(got), fakeToken) {
		t.Fatalf("changed=%v bytes=%d", changed, len(got))
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(got, &messages); err != nil || len(messages) != 3 {
		t.Fatalf("messages = %d, %v", len(messages), err)
	}
	if first := string(messages[0]); !strings.Contains(first, `"id":9007199254740993`) || !strings.Contains(first, "Status: error") || handleIn(t, first) == "" {
		t.Errorf("first = %.200s", first)
	}
	if string(messages[1]) != short || string(messages[2]) != failed {
		t.Errorf("other messages changed: %s %s", messages[1], messages[2])
	}
	batch := "[" + short + ", " + failed + "]"
	if got, changed := BoundMCPResponse(t.TempDir(), []byte(batch)); changed || string(got) != batch {
		t.Errorf("changed a short batch into %s", got)
	}
}
