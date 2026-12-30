package outboundguard

import (
	"html"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/pkg/redact"
	"golang.org/x/text/unicode/norm"
)

var (
	githubReference = regexp.MustCompile(`\bgithub\.com/[^/\s<>]+/[^/\s<>]+/(?:pull|issues|commit)/[^/\s<>)\]]+`)
	ipv4Literal     = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	ipv6Literal     = regexp.MustCompile(`(?i)[0-9a-f:]+:[0-9a-f:.%]+`)
	sharedIPv4      = netip.MustParsePrefix("100.64.0.0/10")

	// These are outbound policy rules for labelled credentials, including
	// values that lack a provider-specific token prefix.
	credentialAssignment = regexp.MustCompile(`(?i)\b(?:[a-z][\w-]*[_-])?(?:password|passwd|pwd|(?:api|access|private|signing|client)[_ -]?key|(?:access|refresh|auth)[_ -]?token|(?:client|signing|webhook)[_ -]?secret|secret)["']?\s*(?:[:=]|\bto\b)\s*["'“‘]?[a-z0-9+/!@#$%_.-]`)
	authorizationHeader  = regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?\s*:\s*["']?(?:bearer|basic|token)\s+[a-z0-9+/_=.-]+`)
	quotedPassword       = regexp.MustCompile(`(?i)\b(?:password|mật khẩu)[^.!?;"“'‘]{0,48}(?:\.\s*(?:enter|use)\s+)?["“'‘][^"”'’\s][^"”'’]*["”'’]`)
	loginCode            = regexp.MustCompile(`(?i)\b(?:otp|(?:one[- ]time|login|verification|recovery|authentication) code|mã xác thực(?: một lần| nội bộ)?|mã đăng nhập)\s*[:=]?\s*(?:\d{6,8}|[a-z0-9]{4}(?:-[a-z0-9]{4}){2})\b`)

	markdownSyntax = strings.NewReplacer("*", "", "_", "", "~", "", "`", "", "\\", "")
	// Common Greek and Cyrillic lookalikes in Latin identifiers. NFKC also
	// covers compatibility forms such as full-width and mathematical letters.
	lookalikes = strings.NewReplacer(
		"Α", "A", "А", "A", "Β", "B", "В", "B", "Ε", "E", "Е", "E", "Η", "H", "Н", "H",
		"Ι", "I", "І", "I", "Ј", "J", "Κ", "K", "К", "K", "Μ", "M", "М", "M", "Ν", "N",
		"Ο", "O", "О", "O", "Ρ", "P", "Р", "P", "С", "C", "Τ", "T", "Т", "T", "Χ", "X",
		"Х", "X", "Υ", "Y", "Ζ", "Z", "а", "a", "е", "e", "і", "i", "ј", "j", "о", "o",
		"р", "p", "с", "c", "х", "x", "у", "y", "ѕ", "s", "ο", "o", "ρ", "p", "ν", "v",
	)
)

func normalize(text string) string {
	text = html.UnescapeString(text)
	// Decode valid escapes independently so an ordinary percent sign elsewhere
	// cannot suppress inspection of an encoded link destination.
	text = percentEscape.ReplaceAllStringFunc(text, func(escaped string) string {
		decoded, _ := url.PathUnescape(escaped)
		return decoded
	})
	text = norm.NFKC.String(strings.ToValidUTF8(text, "�"))
	return lookalikes.Replace(strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r), unicode.Is(unicode.Variation_Selector, r), r == '\u034f':
			return -1
		case unicode.IsSpace(r):
			return ' '
		case unicode.Is(unicode.Pd, r), r == '\u2212':
			return '-'
		default:
			return r
		}
	}, text))
}

var percentEscape = regexp.MustCompile(`(?:%[0-9a-fA-F]{2})+`)

func checkText(messages []string, terms []Term) Reason {
	separate := strings.Join(messages, "\n")
	if reason := checkVariant(separate, terms); reason != "" {
		return reason
	}
	if len(messages) > 1 {
		var joined strings.Builder
		for _, message := range messages {
			joined.WriteString(strings.TrimSpace(message))
		}
		return checkVariant(joined.String(), terms)
	}
	return ""
}

func checkVariant(text string, terms []Term) Reason {
	if len(redact.FindBoundedMarkdownEscaped(text, len(text))) != 0 {
		return Secret
	}
	normalized := normalize(text)
	for _, view := range []string{normalized, markdownSyntax.Replace(normalized)} {
		if reason := checkNormalized(view, terms); reason != "" {
			return reason
		}
	}
	return ""
}

func checkNormalized(text string, terms []Term) Reason {
	if len(redact.Find(text)) != 0 {
		return Secret
	}
	for _, pattern := range []*regexp.Regexp{credentialAssignment, authorizationHeader, quotedPassword, loginCode} {
		if pattern.MatchString(text) {
			return Secret
		}
	}
	text = strings.ToLower(text)
	if githubReference.MatchString(text) {
		return InternalLink
	}
	for _, pattern := range []*regexp.Regexp{ipv4Literal, ipv6Literal} {
		for _, match := range pattern.FindAllString(text, -1) {
			ip, err := netip.ParseAddr(strings.TrimRight(match, "."))
			if err != nil {
				continue
			}
			ip = ip.Unmap()
			if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || sharedIPv4.Contains(ip) {
				return PrivateAddress
			}
		}
	}
	for _, term := range terms {
		value := strings.ToLower(strings.TrimSpace(normalize(term.Value)))
		if value == "" {
			continue
		}
		if term.Kind == "issue_prefix" {
			issue := regexp.MustCompile(`\b` + regexp.QuoteMeta(value) + `-\d+\b`)
			if issue.MatchString(text) {
				return IssueKey
			}
		} else if containsTerm(text, value) {
			return InternalTerm
		}
	}
	return ""
}

func containsTerm(text, value string) bool {
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) }
	for {
		i := strings.Index(text, value)
		if i < 0 {
			return false
		}
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(value):])
		if !isWord(before) && !isWord(after) {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		text = text[i+size:]
	}
}
