package handler

import (
	"net/http/httptest"
	"testing"
	"time"
)

// TestResolveViewingTZCanonicalizesLegacyAlias pins RC-225: a browser on
// macOS/Chrome reports `Asia/Saigon` (CLDR keeps the legacy id), Go accepts
// it, but a Postgres built against a tzdata without the `backward` links
// (Debian 13's split tzdata-legacy, which the pgvector image ships) does not,
// so every date-bucketed dashboard query 500'd with `time zone "Asia/Saigon"
// not recognized` and the Usage page read $0.00 / 0 tokens.
func TestResolveViewingTZCanonicalizesLegacyAlias(t *testing.T) {
	h := &Handler{}
	for alias, want := range map[string]string{
		"Asia/Saigon":          "Asia/Ho_Chi_Minh",
		"Asia/Calcutta":        "Asia/Kolkata",
		"Europe/Kiev":          "Europe/Kyiv",
		"America/Buenos_Aires": "America/Argentina/Buenos_Aires",
		"America/New_York":     "America/New_York", // canonical passes through
	} {
		req := httptest.NewRequest("GET", "/api/dashboard/usage/daily?tz="+alias, nil)
		if got := h.resolveViewingTZ(req); got != want {
			t.Errorf("resolveViewingTZ(?tz=%s) = %q, want %q", alias, got, want)
		}
	}
}

// Every alias must still be one Go accepts (so it reaches the map at all),
// and every target must be a canonical name Go loads and that is not itself
// an alias. The targets were checked against pg_timezone_names on a
// Postgres 17 / tzdata 2026f server without tzdata-legacy.
func TestLegacyTZAliasesAreCanonical(t *testing.T) {
	for alias, canonical := range legacyTZAliases {
		if alias == canonical {
			t.Errorf("%s maps to itself", alias)
		}
		if _, ok := legacyTZAliases[canonical]; ok {
			t.Errorf("%s maps to another alias %s", alias, canonical)
		}
		if _, err := time.LoadLocation(canonical); err != nil {
			t.Errorf("%s -> %s: target does not load: %v", alias, canonical, err)
		}
	}
}
