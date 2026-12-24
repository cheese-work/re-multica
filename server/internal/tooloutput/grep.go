package tooloutput

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxContextLines bounds the lines shown on each side of a match.
	MaxContextLines = 20

	maxPatternRunes = 500
	// maxLineRunes is the most one line may show. A longer one, such as
	// minified JSON, shows the part around its match.
	maxLineRunes  = 400
	leadRunes     = 100
	noticeRunes   = 200
	searchTimeout = 10 * time.Second
)

// Grep returns the lines of a spooled output that match pattern, numbered like
// `grep -n` and with context lines on each side. The result stays under the
// limit of one range read. The pattern is literal text unless regex is set.
func Grep(dir, handle, pattern string, regex bool, context int) (string, error) {
	text, err := load(dir, handle)
	if err != nil {
		return "", err
	}
	if pattern == "" || utf8.RuneCountInString(pattern) > maxPatternRunes {
		return "", fmt.Errorf("the pattern must have 1 to %d characters", maxPatternRunes)
	}
	if !regex {
		pattern = regexp.QuoteMeta(pattern)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	// Matching takes linear time, but a large pattern over a large file can
	// still be slow, and the agent waits for it.
	found := make(chan string, 1)
	go func() { found <- search(text, re, min(max(context, 0), MaxContextLines)) }()
	select {
	case out := <-found:
		return out, nil
	case <-time.After(searchTimeout):
		return "", errors.New("the search took too long; use a simpler pattern")
	}
}

func search(text string, re *regexp.Regexp, context int) string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	matches := map[int][]int{}
	var order []int
	for i, line := range lines {
		if loc := re.FindStringIndex(line); loc != nil {
			matches[i] = loc
			order = append(order, i)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[%d of %d lines match]\n", len(order), len(lines))
	used := utf8.RuneCountInString(out.String())
	offset, counted, next := 0, 0, 0 // offset is where line `counted` starts; next is the first line not printed
	for _, match := range order {
		for i := max(match-context, next); i <= min(match+context, len(lines)-1); i++ {
			for ; counted < i; counted++ {
				offset += utf8.RuneCountInString(lines[counted]) + 1
			}
			row := showLine(i, lines[i], matches[i], offset)
			if i > next && next > 0 {
				row = "--\n" + row
			}
			used += utf8.RuneCountInString(row)
			if used > MaxReadRunes-noticeRunes {
				fmt.Fprintf(&out, "[output limit reached; narrow the pattern, or read on with --offset %d]\n", offset)
				return out.String()
			}
			out.WriteString(row)
			next = i + 1
		}
	}
	return out.String()
}

// showLine formats line i, which starts at character offset of the output.
func showLine(i int, line string, match []int, offset int) string {
	mark, start := "-", 0
	if match != nil {
		mark, start = ":", utf8.RuneCountInString(line[:match[0]])
	}
	total := utf8.RuneCountInString(line)
	if total <= maxLineRunes {
		return fmt.Sprintf("%d%s%s\n", i+1, mark, line)
	}
	note := ""
	if match != nil {
		note = fmt.Sprintf("; match at --offset %d", offset+start)
	}
	from := max(start-leadRunes, 0)
	part := string([]rune(line)[from:min(from+maxLineRunes, total)])
	return fmt.Sprintf("%d%s%s [part of a line of %d characters%s]\n", i+1, mark, part, total, note)
}
