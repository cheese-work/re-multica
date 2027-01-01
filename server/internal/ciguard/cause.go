package ciguard

import (
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"

	"golang.org/x/text/unicode/norm"
)

type causePolicy map[string]*regexp.Regexp

func parseCausePolicy(raw string) causePolicy {
	var p causePolicy
	if json.Unmarshal([]byte(raw), &p) != nil {
		return nil
	}
	for _, key := range []string{"guess", "rank", "cause", "hypothesis", "falsifier", "raw_failure", "inline_example", "file_line", "evidence", "product_number", "period", "version", "link"} {
		if p[key] == nil || p[key].MatchString("") {
			return nil
		}
	}
	return p
}

const policyEnv = "MULTICA_CAUSE_POLICY_JSON"

var configuredPolicy = sync.OnceValue(func() causePolicy {
	p := parseCausePolicy(os.Getenv(policyEnv))
	if p == nil {
		slog.Warn("invalid cause warning policy, warnings disabled")
	}
	return p
})

// CauseNotice is advisory. Only the server operator supplies patterns, never a draft.
func CauseNotice(text string) string {
	if os.Getenv(policyEnv) != "" && configuredPolicy().finding(text) {
		return "Read the data before naming or ranking a cause. Cite a query, run, log, file line or report with period and version for product numbers. If no numbers are available, say so and state what you will measure."
	}
	return ""
}

var (
	causeFence    = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	causeSentence = regexp.MustCompile(`[.!?]\s+|\n`)
	toolPrefix    = regexp.MustCompile(`^[\w.-]+: `)
)

func (p causePolicy) splitText(text string) (prose, fenced string) {
	var lines, code []string
	fence := ""
	raw := false
	for line := range strings.SplitSeq(norm.NFC.String(text), "\n") {
		if m := causeFence.FindStringSubmatch(line); m != nil {
			if fence == "" {
				raw = false
				fence = m[1]
			} else if strings.HasPrefix(m[1], fence) && strings.TrimSpace(line[len(m[0]):]) == "" {
				fence = ""
				code = append(code, "")
			} else {
				code = append(code, line)
			}
			continue
		}
		if fence != "" {
			code = append(code, line)
			continue
		}
		if p["raw_failure"].MatchString(line) {
			raw = true
			continue
		}
		if raw && toolPrefix.MatchString(line) {
			continue
		}
		raw = false
		if trimmed := strings.TrimSpace(line); !strings.HasPrefix(trimmed, ">") {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, "\n"), strings.Join(code, "\n")
}

func (p causePolicy) finding(text string) bool {
	if p == nil {
		return false
	}
	body, fenced := p.splitText(text)
	if !p["guess"].MatchString(body) {
		return false
	}
	evidence := body + "\n\n" + fenced
	cited := p["evidence"].MatchString(evidence) || p["file_line"].MatchString(p["link"].ReplaceAllString(evidence, ""))
	if cited && (!p["product_number"].MatchString(body) || (p["period"].MatchString(body) && p["version"].MatchString(body))) {
		return false
	}
	for paragraph := range strings.SplitSeq(body, "\n\n") {
		paragraph = strings.TrimSpace(paragraph)
		claims := p["inline_example"].ReplaceAllString(paragraph, "")
		if p["hypothesis"].MatchString(paragraph) && p["falsifier"].MatchString(paragraph) && !p["rank"].MatchString(claims) {
			continue
		}
		for _, sentence := range causeSentence.Split(claims, -1) {
			if p["guess"].MatchString(sentence) && (p["cause"].MatchString(sentence) || p["rank"].MatchString(sentence)) {
				return true
			}
		}
	}
	return false
}
