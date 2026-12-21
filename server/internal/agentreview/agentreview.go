// Package agentreview decides the state of one required "agent-review" commit
// status for a pull request. The status is green only when an independent
// reviewer from a different model lab passed the PR's exact current head, base
// and labels, and the changed paths classify as Tier 0-1. Tier 2 never turns
// green, so those PRs keep a manual merge.
//
// The package is pure: callers supply the changed files (both sides of a
// rename), current labels and author labs, and post the returned state.
package agentreview

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	// Version identifies the rule set and decision contract.
	Version = "1.0.0"
	// Context is the commit status context name a ruleset can require.
	Context    = "agent-review"
	Tier2Label = "tier-2"

	Tier01 = "0-1"
	Tier2  = "2"

	StateSuccess = "success"
	StateFailure = "failure"
	StatePending = "pending"
)

type rule struct {
	id       string
	exts     []string
	tokens   []string
	prefixes []string // a path token starting with one of these
	contains []string // a path token containing one of these
	paths    []string // exact path, or a directory prefix ending in "/"
	names    *regexp.Regexp
	// a token starting with a guarded prefix hits unless the path also has
	// one of the unless tokens.
	guarded, unless []string
}

// rules is the central Tier 2 rule set. Any match makes the PR Tier 2.
var rules = []rule{
	{id: "t2-db-schema", exts: []string{"sq", "sqm", "sql", "prisma", "db"},
		tokens: []string{"migration", "migrations", "migrate", "schema", "schemas", "sqldelight", "ddl"}},
	{id: "t2-auth-secrets", exts: []string{"pem", "key", "jks", "keystore", "p12", "pfx", "entitlements"},
		tokens: []string{"auth", "authn", "authz", "oauth", "oidc", "jwt", "rbac", "acl", "sso", "saml", "login",
			"crypto", "cipher", "security", "permission", "permissions", "session", "sessions", "signing"},
		prefixes: []string{"authenticat", "authoriz", "encrypt", "decrypt"},
		contains: []string{"secret", "credential", "password", "passwd", "keystore", "keychain", "oauth", "oidc", "jwt"},
		// Access, task and API tokens are credentials; design tokens are not.
		guarded: []string{"token"},
		unless:  []string{"ui", "design", "style", "styles", "css", "theme", "appearance", "radius", "visual", "markdown", "chart", "charts"},
		names:   regexp.MustCompile(`^(\.env(\..*)?|codeowners|androidmanifest\.xml|network_security_config\.xml|google-services\.json|googleservice-info\.plist|info\.plist|gradle-wrapper\.(properties|jar)|gradlew(\.bat)?)$`)},
	{id: "t2-billing", tokens: []string{"billing", "bill", "payment", "payments", "pay", "payout", "purchase",
		"purchases", "subscription", "subscriptions", "invoice", "invoices", "checkout", "stripe", "iap", "money",
		"wallet", "refund"}},
	{id: "t2-deploy-ci", exts: []string{"tf"},
		tokens: []string{"ci", "cd", "deploy", "deployment", "release", "releases", "fastlane", "dockerfile", "docker",
			"helm", "k8s", "terraform"},
		paths: []string{".github/", "scripts/ci/", "build-logic/", "scripts/check-ui-boundary-controls.sh", "gradle/ui-allowlist.txt"}},
	{id: "t2-public-api", exts: []string{"api", "proto", "graphql", "graphqls", "avsc"},
		tokens: []string{"api", "apis", "sdk", "openapi", "swagger", "protocol", "contract", "contracts"}},
	{id: "t2-instructions", names: regexp.MustCompile(`^(agents|claude|gemini)\.md$`)},
}

// Match is one Tier 2 rule and the paths that triggered it.
type Match struct {
	Rule  string
	Paths []string
}

// Classification is the tier of one changed-file set plus labels.
type Classification struct {
	Tier    string
	Files   []string
	Matches []Match
}

// Classify returns Tier 2 when any path matches a rule, the tier-2 label is
// present, or there are no files (no evidence). Otherwise it returns Tier 0-1.
func Classify(paths, labels []string) Classification {
	files := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.ReplaceAll(p, `\`, "/")
		for strings.HasPrefix(p, "./") {
			p = p[2:]
		}
		if p != "" && !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	slices.Sort(files)
	var matches []Match
	for _, r := range rules {
		var hit []string
		for _, f := range files {
			if r.hits(f) {
				hit = append(hit, f)
			}
		}
		if len(hit) > 0 {
			matches = append(matches, Match{Rule: r.id, Paths: hit})
		}
	}
	if slices.Contains(normLabels(labels), Tier2Label) {
		matches = append(matches, Match{Rule: "t2-label"})
	}
	if len(files) == 0 {
		matches = append(matches, Match{Rule: "t2-no-evidence"})
	}
	tier := Tier01
	if len(matches) > 0 {
		tier = Tier2
	}
	return Classification{Tier: tier, Files: files, Matches: matches}
}

func (r rule) hits(path string) bool {
	lower := strings.ToLower(path)
	base := lower[strings.LastIndex(lower, "/")+1:]
	if i := strings.LastIndex(base, "."); i >= 0 && slices.Contains(r.exts, base[i+1:]) {
		return true
	}
	for _, p := range r.paths {
		if lower == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(lower, p)) {
			return true
		}
	}
	if r.names != nil && r.names.MatchString(base) {
		return true
	}
	tokens := pathTokens(path)
	for _, t := range tokens {
		if slices.Contains(r.tokens, t) ||
			slices.ContainsFunc(r.prefixes, func(x string) bool { return strings.HasPrefix(t, x) }) ||
			slices.ContainsFunc(r.contains, func(x string) bool { return strings.Contains(t, x) }) {
			return true
		}
	}
	return slices.ContainsFunc(tokens, func(t string) bool {
		return slices.ContainsFunc(r.guarded, func(x string) bool { return strings.HasPrefix(t, x) })
	}) &&
		!slices.ContainsFunc(tokens, func(t string) bool { return slices.Contains(r.unless, t) })
}

// pathTokens returns each intact path segment, then its camelCase, acronym and
// digit parts: "a/OAuthAPI_v2" -> [a oauthapi o auth api v2 v 2], so "k8s"
// survives as a token.
func pathTokens(path string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		out = append(out, strings.ToLower(part))
		rs, start := []rune(part), 0
		for i := 1; i <= len(rs); i++ {
			if i == len(rs) || tokenBoundary(rs, i) {
				out = append(out, strings.ToLower(string(rs[start:i])))
				start = i
			}
		}
	}
	return out
}

func tokenBoundary(rs []rune, i int) bool {
	a, b := rs[i-1], rs[i]
	switch {
	case unicode.IsNumber(a) != unicode.IsNumber(b):
		return true
	case unicode.IsLower(a) && unicode.IsUpper(b):
		return true
	case unicode.IsUpper(a) && unicode.IsUpper(b) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
		return true
	}
	return false
}

func normLabels(labels []string) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

// labs are the only model labs Decide accepts, exactly as LabForProvider
// returns them. Any other value, including case variants, is unknown.
var labs = []string{"anthropic", "openai", "google"}

// LabForProvider maps an agent runtime provider to its model lab. Unknown
// providers return "", which Decide treats as an unknown lab.
func LabForProvider(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude":
		return "anthropic"
	case "codex":
		return "openai"
	case "gemini", "antigravity":
		return "google"
	}
	return ""
}

// PR is the pull request's current state as read from the forge.
type PR struct {
	HeadSHA, BaseSHA string
	Labels           []string // nil means unknown; an empty slice means no labels
	Files            []string // changed files; both paths for a rename
	AuthorLabs       []string // lab of every agent that authored a commit
}

// Pass is a recorded independent PASS and the PR state it covered.
type Pass struct {
	HeadSHA, BaseSHA string
	Labels           []string // nil means unknown; an empty slice means no labels
	ReviewerLab      string
}

// Decision is the status to post on the PR head.
type Decision struct {
	State          string
	Description    string // fits GitHub's 140-character limit
	Classification Classification
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Decide returns success only for a Tier 0-1 PR whose current head, base and
// labels equal the PASS, whose author labs are all known, and whose reviewer
// lab differs from every author lab. Tier 2 and lab violations fail; missing
// or stale evidence stays pending until a new review.
func Decide(pr PR, pass *Pass) Decision {
	c := Classify(pr.Files, pr.Labels)
	d := func(state, format string, args ...any) Decision {
		desc := fmt.Sprintf(format, args...)
		if len(desc) > 140 {
			desc = desc[:137] + "..."
		}
		return Decision{State: state, Description: desc, Classification: c}
	}
	if c.Tier == Tier2 {
		ids := make([]string, len(c.Matches))
		for i, m := range c.Matches {
			ids[i] = m.Rule
		}
		return d(StateFailure, "Tier 2 (%s): manual merge required", strings.Join(ids, ","))
	}
	if !fullSHA.MatchString(pr.HeadSHA) || !fullSHA.MatchString(pr.BaseSHA) || pr.Labels == nil {
		return d(StatePending, "Head, base or labels unknown; no decision")
	}
	head := pr.HeadSHA[:7]
	if pass == nil {
		return d(StatePending, "Tier 0-1: waiting for a cross-lab PASS on %s", head)
	}
	if pass.HeadSHA != pr.HeadSHA || pass.BaseSHA != pr.BaseSHA || pass.Labels == nil ||
		!slices.Equal(normLabels(pass.Labels), normLabels(pr.Labels)) {
		return d(StatePending, "PASS covers another head, base or label set; review %s again", head)
	}
	known := func(lab string) bool { return slices.Contains(labs, lab) }
	if len(pr.AuthorLabs) == 0 || !known(pass.ReviewerLab) || slices.ContainsFunc(pr.AuthorLabs, func(l string) bool { return !known(l) }) {
		return d(StateFailure, "Author or reviewer lab unknown; cross-lab review unproven")
	}
	if slices.Contains(pr.AuthorLabs, pass.ReviewerLab) {
		return d(StateFailure, "Reviewer lab %s also authored this PR", pass.ReviewerLab)
	}
	authors := slices.Clone(pr.AuthorLabs)
	slices.Sort(authors)
	return d(StateSuccess, "Tier 0-1 · PASS by %s, authors %s, at %s", pass.ReviewerLab, strings.Join(slices.Compact(authors), "+"), head)
}
