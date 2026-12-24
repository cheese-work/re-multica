// Package tooloutput keeps large tool output out of the model context. The
// redacted text goes to a private file of the agent session, and the model receives its
// two ends and a handle it can read ranges from.
package tooloutput

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/pkg/redact"
)

const (
	// DirEnv names the spool directory of the current agent session. The daemon
	// sets it, and deletes old files from it.
	DirEnv = "MULTICA_TOOL_OUTPUT_DIR"
	// Threshold is the most characters of text one tool response may deliver.
	Threshold = 10000
	// MaxReadRunes keeps one range read under the threshold.
	MaxReadRunes = 9000

	previewRunes = 1500
	handleBytes  = 16
)

// textKeys are the object fields of a tool result that carry text for the
// model, or an object that does. Binary fields such as image data stay as they
// are.
var textKeys = []string{"content", "filenames", "output", "result", "stderr", "stdout", "task", "text"}

// Bound returns value, a decoded tool result of any shape, unchanged when all
// its text together fits the threshold. Otherwise every text in it is redacted
// and each long one replaced by a preview. A list of strings or MCP content
// blocks counts as one text. The shape is kept, because a client drops a replacement that
// does not match it.
func Bound(dir, status string, value any) (any, bool) {
	if textRunes(value) <= Threshold {
		return value, false
	}
	return shorten(dir, status, value), true
}

func textRunes(value any) int {
	switch v := value.(type) {
	case string:
		return utf8.RuneCountInString(v)
	case []any:
		return utf8.RuneCountInString(strings.Join(blockTexts(v), "\n"))
	case map[string]any:
		total := 0
		for _, key := range textKeys {
			total += textRunes(v[key])
		}
		return total
	}
	return 0
}

func shorten(dir, status string, value any) any {
	switch v := value.(type) {
	case string:
		return preview(dir, status, []string{v})[0]
	case []any:
		return shortenBlocks(dir, status, v)
	case map[string]any:
		out := maps.Clone(v)
		for _, key := range textKeys {
			if child, ok := v[key]; ok {
				out[key] = shorten(dir, status, child)
			}
		}
		return out
	}
	return value
}

func blockTexts(blocks []any) []string {
	var texts []string
	for _, block := range blocks {
		if text, _ := blockText(block); text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

// shortenBlocks cuts the text of all blocks as one. Each block that still has
// text, and each block without any, keeps its place and its other fields.
func shortenBlocks(dir, status string, blocks []any) []any {
	texts := preview(dir, status, blockTexts(blocks))
	out := make([]any, 0, len(blocks))
	for _, block := range blocks {
		text, set := blockText(block)
		if text == "" {
			out = append(out, block)
			continue
		}
		if texts[0] != "" {
			out = append(out, set(texts[0]))
		}
		texts = texts[1:]
	}
	return out
}

// blockText returns the text of a list entry and a function that returns the
// entry with another text. A resource's text starts with a line that names it,
// so the saved text shows where each part came from.
func blockText(block any) (string, func(string) any) {
	if text, ok := block.(string); ok {
		return text, func(text string) any { return text }
	}
	m, _ := block.(map[string]any)
	with := func(m map[string]any, key string, value any) map[string]any {
		m = maps.Clone(m)
		m[key] = value
		return m
	}
	switch m["type"] {
	case "text":
		text, _ := m["text"].(string)
		return text, func(text string) any { return with(m, "text", text) }
	case "resource":
		resource, _ := m["resource"].(map[string]any)
		text, _ := resource["text"].(string)
		if text != "" {
			text = fmt.Sprintf("[resource %v %v]\n%s", resource["uri"], resource["mimeType"], text)
		}
		return text, func(text string) any { return with(m, "resource", with(resource, "text", text)) }
	}
	return "", nil
}

// BoundMCPResponse bounds each tools/call result of a JSON-RPC response or
// batch of responses, and drops output schemas from each tools/list result. Anything it does not recognize is returned unchanged.
func BoundMCPResponse(dir string, body []byte) ([]byte, bool) {
	var response any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&response) != nil {
		return body, false
	}
	messages, ok := response.([]any)
	if !ok {
		messages = []any{response}
	}
	changed := false
	for _, message := range messages {
		changed = boundMCPMessage(dir, message) || changed
	}
	if !changed {
		return body, false
	}
	out, err := json.Marshal(response)
	if err != nil {
		return body, false
	}
	return out, true
}

// boundMCPMessage bounds one decoded message in place.
func boundMCPMessage(dir string, message any) bool {
	fields, _ := message.(map[string]any)
	result, _ := fields["result"].(map[string]any)
	if result == nil {
		return false
	}
	if tools, ok := result["tools"].([]any); ok {
		return dropOutputSchemas(tools)
	}
	status := "success"
	if result["isError"] == true {
		status = "error"
	}
	// A large structured copy would reach the model beside the preview, so it
	// is spooled with the text.
	content, _ := result["content"].([]any)
	if value, ok := result["structuredContent"]; ok {
		if data, err := json.Marshal(value); err == nil && utf8.RuneCount(data) > Threshold {
			content = append(content, map[string]any{"type": "text", "text": string(data)})
			delete(result, "structuredContent")
		}
	}
	if textRunes(content) <= Threshold {
		return false
	}
	result["content"] = shortenBlocks(dir, status, content)
	return true
}

// dropOutputSchemas keeps a large structured copy removable: a client refuses
// a result without structuredContent from a tool that declares a schema for it.
func dropOutputSchemas(tools []any) bool {
	changed := false
	for _, tool := range tools {
		if fields, _ := tool.(map[string]any); fields["outputSchema"] != nil {
			delete(fields, "outputSchema")
			changed = true
		}
	}
	return changed
}

// preview redacts texts, saves them as one, and returns what each still shows:
// the notice and the start of the whole, its end, or nothing.
func preview(dir, status string, texts []string) []string {
	shown := make([]string, len(texts))
	for i, text := range texts {
		shown[i] = redact.Text(text)
	}
	all := strings.Join(shown, "\n")
	if whole := redact.Text(strings.Join(texts, "\n")); whole != all {
		// A secret spans texts, so they cannot be shown apart.
		clear(shown)
		shown[0], all = whole, whole
	}
	total := utf8.RuneCountInString(all)
	if total <= 2*previewRunes {
		return shown
	}
	more := "The full output could not be saved; rerun the tool with a narrower request."
	if handle, err := save(dir, all); err == nil {
		more = fmt.Sprintf(`Search it: %s tool-output read %s --grep "text" --context 2 (add --regex for a pattern). Or read a range: --offset %d --limit %d`, cliCommand(), handle, previewRunes, MaxReadRunes)
	}
	start := 0 // where the text begins in the whole
	for i, text := range shown {
		runes := []rune(text)
		head := min(max(previewRunes-start, 0), len(runes))
		tail := min(max(total-previewRunes-start, head), len(runes))
		cut := ""
		if start <= previewRunes && previewRunes <= start+len(runes) {
			cut = fmt.Sprintf("\n[… %d characters omitted …]\n", total-2*previewRunes)
		}
		shown[i] = string(runes[:head]) + cut + string(runes[tail:])
		start += len(runes) + 1
	}
	shown[0] = fmt.Sprintf("[Large tool output: %d characters, secrets redacted. Status: %s. %s]\n%s", total, status, more, shown[0])
	left := 0
	for _, text := range shown {
		left += utf8.RuneCountInString(text)
	}
	count(dir, "cut", total-left)
	return shown
}

// cliCommand starts the read command in a POSIX shell. On Windows the agent may
// use PowerShell or Git Bash, and the task brief says how each runs `multica`.
func cliCommand() string {
	if runtime.GOOS == "windows" {
		return "multica"
	}
	return `"$MULTICA_CLI_PATH"`
}

func save(dir, text string) (string, error) {
	if dir == "" {
		return "", errors.New("no tool output directory")
	}
	// Only the last directory: the daemon owns the ones above it.
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	raw := make([]byte, handleBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	handle := hex.EncodeToString(raw)
	return handle, os.WriteFile(filepath.Join(dir, handle), []byte(text), 0o600)
}

// Read returns up to limit characters of a spooled output from offset, and the
// output's length.
func Read(dir, handle string, offset, limit int) (string, int, error) {
	text, err := load(dir, handle)
	if err != nil {
		return "", 0, err
	}
	runes := []rune(text)
	if limit <= 0 || limit > MaxReadRunes {
		limit = MaxReadRunes
	}
	start := min(max(offset, 0), len(runes))
	return string(runes[start:min(start+limit, len(runes))]), len(runes), nil
}

// load returns a whole spooled output. A handle is only found in the agent
// session that produced it.
func load(dir, handle string) (string, error) {
	notFound := fmt.Errorf("no tool output %q in this session; it may have expired, so rerun the tool", handle)
	isHex := func(r rune) bool { return strings.ContainsRune("0123456789abcdef", r) }
	if dir == "" || len(handle) != 2*handleBytes || slices.ContainsFunc([]rune(handle), func(r rune) bool { return !isHex(r) }) {
		return "", notFound
	}
	data, err := os.ReadFile(filepath.Join(dir, handle))
	if err != nil {
		return "", notFound
	}
	return string(data), nil
}
