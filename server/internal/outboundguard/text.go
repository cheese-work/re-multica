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

// labelQualifier is what may stand between a credential label and its value.
const labelQualifier = `(?:\s+(?:mới|của (?:bạn|anh|chị|em)|for [\w.@-]+))*`

var (
	githubReference = regexp.MustCompile(`\bgithub\.com/[^/\s<>]+/[^/\s<>]+/(?:pull|issues|commit)/[^/\s<>)\]]+`)
	ipv4Literal     = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	ipv6Literal     = regexp.MustCompile(`(?i)[0-9a-f:]+:[0-9a-f:.%]+`)
	sharedIPv4      = netip.MustParsePrefix("100.64.0.0/10")

	// These are outbound policy rules for labelled credentials, including
	// values that lack a provider-specific token prefix.
	// Groups: connector, opening quote, value. isCredential decides whether the
	// value is a credential or ordinary prose.
	credentialAssignment = regexp.MustCompile(`(?i)\b(?:(?:[a-z][\w-]*[_-])?(?:password|passwd|pwd|passcode|(?:api|access|private|signing|client|secret)[_ -]?key|(?:api|access|refresh|auth)[_ -]?token|token|(?:client|signing|webhook)[_ -]?secret|secret|session[_-]?id)|mật khẩu|mat khau|khóa api|khóa bí mật|mã bí mật|mã token)["']?` +
		labelQualifier + `(\s*[:=]|\s+(?:is|to)\b\s*:?|\s+là[\s:])\s*(["'“‘]?)([^\s"'“”‘’]+)`)
	cookieHeader        = regexp.MustCompile(`(?i)\b(?:set-)?cookie\s*:\s*[^\s=;]+=[^\s;]{6,}`)
	authorizationHeader = regexp.MustCompile(`(?i)\b(?:proxy-)?authorization["']?\s*:\s*["']?(?:bearer|basic|token)\s+[a-z0-9+/_=.-]+`)
	quotedPassword      = regexp.MustCompile(`(?i)\b(?:password|mật khẩu)[^.!?;"“'‘]{0,48}(?:\.\s*(?:enter|use)\s+)?["“'‘][^"”'’\s][^"”'’]*["”'’]`)
	loginCode           = regexp.MustCompile(`(?i)\b(?:otp|(?:one[- ]time|login|verification|recovery|authentication) code|mã (?:xác thực(?: một lần| nội bộ)?|đăng nhập|otp))` +
		labelQualifier + `\s*(?:[:=]|\bis\b|là)?\s*:?\s*(?:\d{6,8}|[a-z0-9]{4}(?:-[a-z0-9]{4}){2})\b`)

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
	// Normalisation folds line breaks, so labelled values are also read per
	// line to see where an assignment ends.
	for _, line := range strings.Split(text, "\n") {
		view := normalize(line)
		if hasLabelledCredential(view) || hasLabelledCredential(markdownSyntax.Replace(view)) {
			return Secret
		}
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
	for _, pattern := range []*regexp.Regexp{authorizationHeader, cookieHeader, quotedPassword, loginCode} {
		if pattern.MatchString(text) {
			return Secret
		}
	}
	if hasLabelledCredential(text) {
		return Secret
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

func hasLabelledCredential(text string) bool {
	for _, m := range credentialAssignment.FindAllStringSubmatchIndex(text, -1) {
		connector, quote := strings.TrimSpace(text[m[2]:m[3]]), text[m[4]:m[5]]
		// Prose does not use "=" or quote its next word after a label.
		if connector == "=" || quote != "" || isCredential(text[m[6]:m[7]]) {
			return true
		}
		// "Password: swordfish" ends at the value; "Password: at least ..." goes on.
		if connector == ":" && strings.Trim(text[m[7]:], " .,;!?)]}") == "" {
			return true
		}
	}
	return false
}

// isCredential reports whether a value looks generated or chosen as a secret
// rather than a word of a sentence.
func isCredential(value string) bool {
	value = strings.Trim(value, ".,;:!?()[]{}")
	if utf8.RuneCountInString(value) < 6 {
		return false
	}
	if strings.ContainsAny(value, "0123456789@#$%^&+=/!") {
		return true
	}
	var lower bool
	for _, r := range value {
		if lower && unicode.IsUpper(r) {
			return true
		}
		lower = unicode.IsLower(r)
	}
	return false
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
