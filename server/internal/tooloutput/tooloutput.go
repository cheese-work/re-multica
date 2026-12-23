// Package tooloutput keeps large tool output out of the model context. The
// redacted text goes to a private file of the task, and the model receives its
// two ends and a handle it can read ranges from.
package tooloutput

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/pkg/redact"
)

const (
	// DirEnv names the current task's spool directory. The daemon sets it, and
	// removes the directory with the task's temp directory.
	DirEnv = "MULTICA_TOOL_OUTPUT_DIR"
	// Threshold is the most characters of text one tool response may deliver.
	Threshold = 10000
	// MaxReadRunes keeps one range read under the threshold.
	MaxReadRunes = 9000

	previewRunes = 1500
	handleBytes  = 16
)

// textKeys are the object fields of a tool result that carry text for the
// model. Binary fields such as image data stay as they are.
var textKeys = []string{"content", "output", "result", "stderr", "stdout", "text"}

// Bound returns value, a decoded tool result of any shape, with each long text
// replaced by a preview. A list of MCP content blocks counts as one text. The
// shape is kept, because a client drops a replacement that does not match it.
func Bound(dir, status string, value any) (any, bool) {
	switch v := value.(type) {
	case string:
		if utf8.RuneCountInString(v) > Threshold {
			return preview(dir, status, v), true
		}
	case []any:
		return boundBlocks(dir, status, v)
	case map[string]any:
		out, changed := maps.Clone(v), false
		for _, key := range textKeys {
			if child, ok := Bound(dir, status, v[key]); ok {
				out[key], changed = child, true
			}
		}
		if changed {
			return out, true
		}
	}
	return value, false
}

func boundBlocks(dir, status string, blocks []any) ([]any, bool) {
	var texts []string
	var kept []any
	for _, block := range blocks {
		if text, ok := blockText(block); ok {
			texts = append(texts, text)
		} else {
			kept = append(kept, block)
		}
	}
	text := strings.Join(texts, "\n")
	if utf8.RuneCountInString(text) <= Threshold {
		return blocks, false
	}
	return append([]any{map[string]any{"type": "text", "text": preview(dir, status, text)}}, kept...), true
}

func blockText(block any) (string, bool) {
	m, _ := block.(map[string]any)
	switch m["type"] {
	case "text":
		text, ok := m["text"].(string)
		return text, ok
	case "resource":
		resource, _ := m["resource"].(map[string]any)
		text, ok := resource["text"].(string)
		return text, ok
	}
	return "", false
}

func preview(dir, status, text string) string {
	runes := []rune(redact.Text(text))
	if len(runes) <= 2*previewRunes {
		return string(runes)
	}
	more := "The full output could not be saved; rerun the tool with a narrower request."
	if handle, err := save(dir, string(runes)); err == nil {
		more = fmt.Sprintf(`Read a range: "$MULTICA_CLI_PATH" tool-output read %s --offset %d --limit %d`, handle, previewRunes, MaxReadRunes)
	}
	return fmt.Sprintf("[Large tool output: %d characters, secrets redacted. Status: %s. %s]\n%s\n[… %d characters omitted …]\n%s",
		len(runes), status, more, string(runes[:previewRunes]), len(runes)-2*previewRunes, string(runes[len(runes)-previewRunes:]))
}

func save(dir, text string) (string, error) {
	if dir == "" {
		return "", errors.New("no tool output directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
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
// output's length. A handle is only found in the task that produced it.
func Read(dir, handle string, offset, limit int) (string, int, error) {
	notFound := fmt.Errorf("no tool output %q in this task", handle)
	isHex := func(r rune) bool { return strings.ContainsRune("0123456789abcdef", r) }
	if dir == "" || len(handle) != 2*handleBytes || slices.ContainsFunc([]rune(handle), func(r rune) bool { return !isHex(r) }) {
		return "", 0, notFound
	}
	data, err := os.ReadFile(filepath.Join(dir, handle))
	if err != nil {
		return "", 0, notFound
	}
	runes := []rune(string(data))
	if limit <= 0 || limit > MaxReadRunes {
		limit = MaxReadRunes
	}
	start := min(max(offset, 0), len(runes))
	return string(runes[start:min(start+limit, len(runes))]), len(runes), nil
}
