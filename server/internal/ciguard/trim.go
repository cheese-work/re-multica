// Package ciguard keeps agent task runs from spending tokens on CI.
package ciguard

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/pkg/redact"
)

// DefaultMaxChars is the default length of a CI log summary.
const DefaultMaxChars = 3000

// Line length cap, tail line cap, header budget and block separator.
const maxLineChars, maxTailLines, headerChars, separator = 240, 20, 100, "\n...\n"

var errorMarker = regexp.MustCompile(`FAIL|Error|Exception|panic:|FAILURE:|AssertionError|--- FAIL:`)

// TrimLog redacts secrets in a CI log, then returns it whole when it fits in
// maxChars characters. A longer log becomes a summary of at most maxChars:
// error-marker lines with one line of context on each side, earliest first,
// then the log's last lines, with long lines cut in the middle. Its first line
// states how many error blocks were left out. Redacting first means no cut can
// expose part of a secret. The same input always gives the same summary.
func TrimLog(log string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = DefaultMaxChars
	}
	log = strings.ReplaceAll(redact.Text(log), "\r\n", "\n")
	if utf8.RuneCountInString(log) <= maxChars {
		return log
	}
	lines := strings.Split(strings.TrimRight(log, "\n"), "\n")
	// Error blocks: each marker line with one line around it; touching blocks merge.
	var blocks [][2]int
	for i, line := range lines {
		lines[i] = cutMiddle(line, maxLineChars)
		if !errorMarker.MatchString(line) {
			continue
		}
		lo, hi := max(i-1, 0), min(i+1, len(lines)-1)
		if n := len(blocks); n > 0 && lo <= blocks[n-1][1]+1 {
			blocks[n-1][1] = hi
		} else {
			blocks = append(blocks, [2]int{lo, hi})
		}
	}

	// The tail takes the last lines that fit in a third of the budget.
	tailStart, tailSize := len(lines), 0
	for tailStart > 0 && len(lines)-tailStart < maxTailLines {
		n := utf8.RuneCountInString(lines[tailStart-1]) + 1
		if tailSize+n > maxChars/3 {
			break
		}
		tailStart, tailSize = tailStart-1, tailSize+n
	}
	tail := strings.Join(lines[tailStart:], "\n")

	// Blocks before the tail are kept whole, earliest first, while they fit.
	// The first one is cut to the budget rather than lost. A block is omitted
	// only when none of its lines is shown, so one the tail reaches is not.
	budget := maxChars - headerChars - utf8.RuneCountInString(tail) - len(separator)
	var pieces []string
	omitted := 0
	for _, b := range blocks {
		if b[0] >= tailStart {
			break
		}
		text := []rune(strings.Join(lines[b[0]:min(b[1], tailStart-1)+1], "\n"))
		if len(pieces) == 0 && len(text)+len(separator) > budget {
			text = text[:max(budget-len(separator), 0)]
		}
		switch {
		case len(text) > 0 && len(text)+len(separator) <= budget:
			pieces, budget = append(pieces, string(text)), budget-len(text)-len(separator)
		case b[1] < tailStart:
			omitted++
		}
	}
	if tail != "" {
		pieces = append(pieces, tail)
	}
	out := fmt.Sprintf("[CI log summary of %d lines, secrets redacted; omitted %d of %d error blocks]\n", len(lines), omitted, len(blocks)) +
		strings.Join(pieces, separator)
	if r := []rune(out); len(r) > maxChars {
		out = string(r[:maxChars]) // only a maxChars smaller than the header gets here
	}
	return out
}

// cutMiddle shortens a line longer than limit characters by removing its middle.
func cutMiddle(line string, limit int) string {
	r := []rune(line)
	if len(r) <= limit {
		return line
	}
	keep := (limit - 20) / 2
	return fmt.Sprintf("%s …[%d chars]… %s", string(r[:keep]), len(r)-2*keep, string(r[len(r)-keep:]))
}
