package agentreview

import (
	"strings"
	"testing"
)

func ruleIDs(paths []string, labels ...string) []string {
	var out []string
	for _, m := range Classify(paths, labels).Matches {
		out = append(out, m.Rule)
	}
	return out
}

func TestClassifyTier2Boundaries(t *testing.T) {
	cases := map[string]string{
		"server/migrations/990002_review.up.sql":         "t2-db-schema",
		"data/src/commonMain/sqldelight/app/db/Store.sq": "t2-db-schema",
		"server/internal/auth/jwt.go":                    "t2-auth-secrets",
		"domain/SecretStore.kt":                          "t2-auth-secrets",
		"server/internal/agentsecret/store.go":           "t2-auth-secrets",
		"app/OAuthCallback.kt":                           "t2-auth-secrets",
		".env.production":                                "t2-auth-secrets",
		"CODEOWNERS":                                     "t2-auth-secrets",
		"app/billing/Plan.kt":                            "t2-billing",
		"ui/PaymentSheet.tsx":                            "t2-billing",
		".github/workflows/ci.yml":                       "t2-deploy-ci",
		"deploy/prod.sh":                                 "t2-deploy-ci",
		"Dockerfile.web":                                 "t2-deploy-ci",
		"infra/main.tf":                                  "t2-deploy-ci",
		"proto/mount.proto":                              "t2-public-api",
		"docs/openapi.yaml":                              "t2-public-api",
		"packages/sdk/client.ts":                         "t2-public-api",
		"CLAUDE.md":                                      "t2-instructions",
		"AGENTS.md":                                      "t2-instructions",
		// Review round 1 (RC-275): paths the v1.0.0 port wrongly approved.
		"build-logic/src/main/kotlin/Conventions.kt":         "t2-deploy-ci",
		"gradle/ui-allowlist.txt":                            "t2-deploy-ci",
		"scripts/check-ui-boundary-controls.sh":              "t2-deploy-ci",
		"infra/k8s/service.yaml":                             "t2-deploy-ci",
		"server/internal/handler/personal_access_token.go":   "t2-auth-secrets",
		"server/internal/middleware/task_token_workspace.go": "t2-auth-secrets",
		"server/internal/connectedapps/token.go":             "t2-auth-secrets",
		"server/internal/lark/http_client_tokenrefresh.go":   "t2-auth-secrets",
		// Review round 2: explicit credential names win over a design context.
		"packages/ui/AccessToken.tsx":         "t2-auth-secrets",
		"packages/ui/styles/api-tokens.css":   "t2-auth-secrets",
		"apps/web/lib/refreshtoken.ts":        "t2-auth-secrets",
		"design/theme/session_token_store.go": "t2-auth-secrets",
		"server/internal/mcpoauth/service.go": "t2-auth-secrets",
	}
	for path, want := range cases {
		got := Classify([]string{path}, nil)
		if got.Tier != Tier2 || !contains(ruleIDs([]string{path}), want) {
			t.Errorf("%s: tier %s rules %v, want Tier 2 with %s", path, got.Tier, ruleIDs([]string{path}), want)
		}
	}
}

func TestClassifyTier01AndMixed(t *testing.T) {
	low := []string{"docs/guide.md", "apps/web/components/button.tsx", "server/internal/issueposition/order_test.go",
		// Design tokens are not credentials.
		"packages/ui/styles/tokens.css", "scripts/check-ui-radius-tokens.mjs", "apps/mobile/lib/radius-tokens.json",
		"packages/core/appearance/embed-tokens.ts", "apps/mobile/components/ui/input-tokens.ts",
		// Erus design-token module and controls stay Tier 0-1, as in merge-tier v1.0.0.
		"tokens/src/commonMain/kotlin/erus/tokens/ErusTokens.kt", "tokens/src/commonMain/kotlin/erus/tokens/ColorTokens.kt",
		"tools/motion-lint/templates/MotionTokens.kt", "design/phase1/approved/ds-components-token-spacing.html"}
	if got := Classify(low, []string{"enhancement"}); got.Tier != Tier01 || len(got.Matches) != 0 {
		t.Fatalf("low-risk files: %+v, want Tier 0-1 with no rules", got)
	}
	// Highest tier wins: one Tier 2 file among low-risk files makes the whole PR Tier 2.
	if got := Classify(append(low, "server/internal/auth/session.go"), nil); got.Tier != Tier2 {
		t.Fatalf("mixed PR: tier %s, want Tier 2", got.Tier)
	}
	// Renames are passed as both paths, so moving a secret store under a harmless name stays Tier 2.
	if got := Classify([]string{"domain/SecretStore.kt", "domain/Vault.kt"}, nil); got.Tier != Tier2 {
		t.Fatalf("rename: tier %s, want Tier 2", got.Tier)
	}
	if r := ruleIDs(low, " Tier-2 "); len(r) != 1 || r[0] != "t2-label" {
		t.Fatalf("tier-2 label: rules %v, want [t2-label]", r)
	}
	if r := ruleIDs(nil); len(r) != 1 || r[0] != "t2-no-evidence" {
		t.Fatalf("empty diff: rules %v, want [t2-no-evidence]", r)
	}
}

func TestLabForProvider(t *testing.T) {
	for provider, lab := range map[string]string{"claude": "anthropic", "Codex": "openai", "gemini": "google", "antigravity": "google", "hermes": "", "": ""} {
		if got := LabForProvider(provider); got != lab {
			t.Errorf("LabForProvider(%q) = %q, want %q", provider, got, lab)
		}
	}
}

// A model's lab comes from its family prefix; anything else is unknown, so a
// run preset tier cannot move an agent across labs unnoticed (RC-331).
func TestLabForModel(t *testing.T) {
	for model, lab := range map[string]string{
		"claude-opus-5-5": "anthropic", "Claude-Sonnet-5-5": "anthropic", "gpt-6-luna": "openai", "gpt-6.3-astra": "openai",
		"gemini-3-pro": "google", "helium": "", "gpt": "", "": "", "my-claude-proxy": "",
	} {
		if got := LabForModel(model); got != lab {
			t.Errorf("LabForModel(%q) = %q, want %q", model, got, lab)
		}
	}
}

const (
	headH = "1111111111111111111111111111111111111111"
	baseB = "2222222222222222222222222222222222222222"
	baseC = "3333333333333333333333333333333333333333"
)

func greenPR() PR {
	return PR{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, Files: []string{"docs/guide.md"}, AuthorLabs: []string{"anthropic"}}
}

func greenPass() *Pass {
	return &Pass{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"Enhancement"}, ReviewerLab: "openai"}
}

func TestDecideGreenOnlyForExactCrossLabTier01(t *testing.T) {
	d := Decide(greenPR(), greenPass())
	if d.State != StateSuccess {
		t.Fatalf("exact cross-lab Tier 0-1 PASS: %+v, want success", d)
	}
	if !strings.Contains(d.Description, "111111") || len(d.Description) > 140 {
		t.Fatalf("description %q must name the head and fit GitHub's 140 chars", d.Description)
	}
}

func TestDecideInvalidatesEarlierGreenAtSameHead(t *testing.T) {
	if d := Decide(greenPR(), greenPass()); d.State != StateSuccess {
		t.Fatalf("precondition: %+v, want success", d)
	}
	labelled := greenPR()
	labelled.Labels = append(labelled.Labels, "tier-2")
	if d := Decide(labelled, greenPass()); d.State != StatePending {
		t.Fatalf("tier-2 label added at the same head: %+v, want pending for changed labels", d)
	}
	retargeted := greenPR()
	retargeted.BaseSHA = baseC
	if d := Decide(retargeted, greenPass()); d.State != StatePending {
		t.Fatalf("base retargeted at the same head: %+v, want pending (stale PASS)", d)
	}
	relabelled := greenPR()
	relabelled.Labels = []string{}
	if d := Decide(relabelled, greenPass()); d.State != StatePending {
		t.Fatalf("label removed at the same head: %+v, want pending (stale PASS)", d)
	}
}

func TestDecideRequiresKnownLabelSets(t *testing.T) {
	unlabelled := greenPR()
	unlabelled.Labels = []string{}
	emptyPass := greenPass()
	emptyPass.Labels = []string{}
	if d := Decide(unlabelled, emptyPass); d.State != StateSuccess {
		t.Fatalf("explicit empty label sets on both sides: %+v, want success", d)
	}
	unknown := greenPR()
	unknown.Labels = nil
	if d := Decide(unknown, emptyPass); d.State == StateSuccess {
		t.Fatalf("PR labels omitted, PASS for []: %+v, want not success", d)
	}
	omittedPass := greenPass()
	omittedPass.Labels = nil
	if d := Decide(unlabelled, omittedPass); d.State == StateSuccess {
		t.Fatalf("PASS labels omitted, PR labels []: %+v, want not success", d)
	}
}

func TestDecideRejectsNonCanonicalLabs(t *testing.T) {
	cases := map[string]struct {
		authors  []string
		reviewer string
	}{
		"unknown author":             {[]string{"unknown"}, "openai"},
		"unknown reviewer":           {[]string{"anthropic"}, "unknown"},
		"case-variant same lab":      {[]string{"OpenAI"}, "openai"},
		"case-variant reviewer":      {[]string{"anthropic"}, "Anthropic"},
		"padded author":              {[]string{" openai"}, "openai"},
		"unknown author among known": {[]string{"anthropic", "meta"}, "openai"},
	}
	for name, c := range cases {
		pr := greenPR()
		pr.AuthorLabs = c.authors
		pass := greenPass()
		pass.ReviewerLab = c.reviewer
		if d := Decide(pr, pass); d.State != StateFailure {
			t.Errorf("%s: %+v, want failure", name, d)
		}
	}
}

func TestDecideRefusesMissingStaleOrSameLabEvidence(t *testing.T) {
	newHead := greenPR()
	newHead.HeadSHA = baseC
	cases := map[string]struct {
		pr    PR
		pass  *Pass
		state string
	}{
		"no PASS":              {greenPR(), nil, StatePending},
		"stale head":           {newHead, greenPass(), StatePending},
		"Tier 2 path":          {PR{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, Files: []string{".github/workflows/ci.yml"}, AuthorLabs: []string{"anthropic"}}, greenPass(), StateSuccess},
		"same-lab reviewer":    {greenPR(), &Pass{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, ReviewerLab: "anthropic"}, StateFailure},
		"reviewer in mixed":    {PR{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, Files: []string{"docs/a.md"}, AuthorLabs: []string{"anthropic", "openai"}}, greenPass(), StateFailure},
		"unknown author lab":   {PR{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, Files: []string{"docs/a.md"}, AuthorLabs: []string{"anthropic", ""}}, greenPass(), StateFailure},
		"no author labs":       {PR{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, Files: []string{"docs/a.md"}}, greenPass(), StateFailure},
		"unknown reviewer lab": {greenPR(), &Pass{HeadSHA: headH, BaseSHA: baseB, Labels: []string{"enhancement"}, ReviewerLab: ""}, StateFailure},
		"short head SHA":       {PR{HeadSHA: "111111", BaseSHA: baseB, Labels: []string{"enhancement"}, Files: []string{"docs/a.md"}, AuthorLabs: []string{"anthropic"}}, &Pass{HeadSHA: "111111", BaseSHA: baseB, Labels: []string{"enhancement"}, ReviewerLab: "openai"}, StatePending},
	}
	for name, c := range cases {
		if d := Decide(c.pr, c.pass); d.State != c.state || len(d.Description) > 140 {
			t.Errorf("%s: %+v, want %s within 140 chars", name, d, c.state)
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestDecideHoldIsTheMergeStop(t *testing.T) {
	pr, pass := greenPR(), greenPass()
	pr.Files = []string{"server/migrations/change.sql"}
	if got := Decide(pr, pass); got.State != StateSuccess {
		t.Fatal("tier is advisory:", got)
	}
	pr.Labels = append(pr.Labels, "hold")
	if got := Decide(pr, pass); got.State != StateFailure {
		t.Fatal("hold must block:", got)
	}
}

func TestDecideCleanSessionStillRejectsSelfReview(t *testing.T) {
	pr, pass := greenPR(), greenPass()
	pass.ReviewerLab, pass.ReviewerName, pass.SameLabCleanSession = "anthropic", "Reviewer (Multica)", true
	pr.AuthorNames = []string{"Author (Multica)"}
	if got := Decide(pr, pass); got.State != StateSuccess {
		t.Fatal(got)
	}
	pr.AuthorNames = append(pr.AuthorNames, pass.ReviewerName)
	if got := Decide(pr, pass); got.State != StateFailure {
		t.Fatal(got)
	}
}

func TestDecideMixedLabCleanSession(t *testing.T) {
	for _, tc := range []struct {
		name, model, state string
		files              []string
		authorModels       []string
	}{
		{"ordinary with another model", "claude-sonnet-5-6", StateSuccess, []string{"docs/a.md"}, []string{"claude-opus-5-5", "gpt-6"}},
		{"higher risk", "claude-sonnet-5-6", StateFailure, []string{"server/migrations/a.sql"}, []string{"claude-opus-5-5", "gpt-6"}},
		{"author model", "Claude-Opus-5-5", StateFailure, []string{"docs/a.md"}, []string{"claude-opus-5-5", "gpt-6"}},
		{"unproven reviewer model", "", StateFailure, []string{"docs/a.md"}, []string{"claude-opus-5-5", "gpt-6"}},
		{"unknown author model", "claude-sonnet-5-6", StateFailure, []string{"docs/a.md"}, []string{"claude-opus-5-5", ""}},
	} {
		pr, pass := greenPR(), greenPass()
		pr.Files, pr.AuthorLabs, pr.AuthorModels = tc.files, []string{"anthropic", "openai"}, tc.authorModels
		pass.ReviewerLab, pass.ReviewerName, pass.ReviewerModel, pass.SameLabCleanSession = "anthropic", "Reviewer (Multica)", tc.model, true
		if got := Decide(pr, pass); got.State != tc.state || len(got.Description) > 140 {
			t.Errorf("%s: %+v, want %s", tc.name, got, tc.state)
		}
	}
}

func TestDecideHoldRemovalPreservesPass(t *testing.T) {
	pr, pass := greenPR(), greenPass()
	pass.Labels = append(pass.Labels, " HOLD ")
	if got := Decide(pr, pass); got.State != StateSuccess {
		t.Fatalf("after removing hold: %+v, want success", got)
	}
	pr.Labels = append(pr.Labels, "tier-2")
	if got := Decide(pr, pass); got.State != StatePending {
		t.Fatalf("after adding a scope label: %+v, want pending", got)
	}
}
