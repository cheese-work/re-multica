package tooloutput

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// Counts is what the spool did in one run. Sizes are in characters.
type Counts struct {
	Cut             int `json:"results_cut"`
	Removed         int `json:"characters_removed"`
	Read            int `json:"characters_read_back"`
	Repeated        int `json:"repeated_calls"`
	CommentPosts    int `json:"-"`
	CommentsChecked int `json:"-"`
	CommentWarnings int `json:"-"`
}

// countsFile is next to the spool directory, not in it, so that directory holds
// only outputs.
func countsFile(dir string) string { return dir + ".counts" }

// count adds one event. The hook, the reader and the daemon are separate
// processes, so each appends a line. Counts are for reporting only: an event
// that cannot be written, for example in a sandbox, is not counted.
func count(dir, event string, value any) {
	if dir == "" {
		return
	}
	file, err := os.OpenFile(countsFile(dir), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = fmt.Fprintf(file, "%s %v\n", event, value)
}

// CountRead records text that the agent read back.
func CountRead(dir, text string) { count(dir, "read", utf8.RuneCountInString(text)) }

// CountCall records a tool call whose result was cut, by a hash of its input.
func CountCall(dir, tool string, input []byte) {
	count(dir, "call", fmt.Sprintf("%x", sha256.Sum256(append([]byte(tool+"\x00"), input...))))
}

// CountCommentPost records a saved comment. A negative count means no check ran.
func CountCommentPost(dir string, warnings int) { count(dir, "comment", warnings) }

// TakeCounts returns the counts of the run in dir and clears them.
func TakeCounts(dir string) (c Counts) {
	data, _ := os.ReadFile(countsFile(dir))
	_ = os.Remove(countsFile(dir))
	calls := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		event, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		n := 0
		_, _ = fmt.Sscan(value, &n)
		switch event {
		case "comment":
			c.CommentPosts++
			if n >= 0 {
				c.CommentsChecked++
				c.CommentWarnings += n
			}
		case "cut":
			c.Cut++
			c.Removed += n
		case "read":
			c.Read += n
		case "call":
			if calls[value] {
				c.Repeated++
			}
			calls[value] = true
		}
	}
	return c
}
