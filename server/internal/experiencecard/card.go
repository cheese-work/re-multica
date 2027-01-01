package experiencecard

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/pkg/redact"
)

type Scope struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type Card struct {
	Kind       string   `json:"kind"`
	Tried      string   `json:"tried"`
	Expected   string   `json:"expected"`
	Happened   string   `json:"happened"`
	Result     string   `json:"result"`
	AppliesTo  []Scope  `json:"applies_to"`
	Evidence   []string `json:"evidence"`
	RecheckOn  string   `json:"recheck_on"`
	SampleSize *int     `json:"sample_size,omitempty"`
}

func (c Card) Validate() error {
	switch c.Kind {
	case "mistake", "experiment", "approach":
	default:
		return errors.New("kind must be mistake, experiment, or approach")
	}
	switch c.Result {
	case "works", "avoid", "unknown":
	default:
		return errors.New("result must be works, avoid, or unknown")
	}
	if (c.Kind == "experiment" && c.SampleSize == nil) || (c.SampleSize != nil && *c.SampleSize <= 0) {
		return errors.New("an experiment requires a positive sample_size")
	}
	for _, claim := range []string{c.Tried, c.Expected, c.Happened} {
		if strings.TrimSpace(claim) == "" || utf8.RuneCountInString(claim) > 300 {
			return errors.New("tried, expected, and happened must each contain 1 to 300 characters")
		}
		if strings.ContainsRune(claim, 0) || redact.Prose(claim) != claim {
			return errors.New("claims cannot contain credentials or null characters")
		}
	}
	if _, err := time.Parse(time.DateOnly, c.RecheckOn); err != nil {
		return errors.New("recheck_on must be a date (YYYY-MM-DD)")
	}
	if len(c.AppliesTo) == 0 || len(c.AppliesTo) > 10 {
		return errors.New("applies_to requires 1 to 10 scopes")
	}
	for _, scope := range c.AppliesTo {
		switch scope.Kind {
		case "repo", "path", "tool", "area":
		default:
			return errors.New("scope kind must be repo, path, tool, or area")
		}
		if strings.TrimSpace(scope.Value) == "" || utf8.RuneCountInString(scope.Value) > 300 ||
			strings.IndexFunc(scope.Value, unicode.IsControl) >= 0 || redact.Prose(scope.Value) != scope.Value {
			return errors.New("scope requires a short value without credentials or control characters")
		}
	}
	if len(c.Evidence) == 0 || len(c.Evidence) > 10 {
		return errors.New("evidence requires 1 to 10 links")
	}
	for i, link := range c.Evidence {
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
			len(link) > 500 || redact.Prose(link) != link ||
			strings.IndexFunc(link, unicode.IsSpace) >= 0 {
			return fmt.Errorf("evidence link %d must be an HTTPS URL without credentials", i+1)
		}
		decoded, err := url.PathUnescape(link)
		if err != nil || redact.Prose(decoded) != decoded || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
			return fmt.Errorf("evidence link %d contains invalid encoding or credentials", i+1)
		}
	}
	return nil
}
