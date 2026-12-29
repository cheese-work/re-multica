package runpreset

import "testing"

func TestDifficultyRules(t *testing.T) {
	for _, tc := range []struct {
		text, role string
		pin        Tier
		failed     bool
		want       Work
		reason     string
	}{
		{"drop the backup volume", "", "", false, Protected, "irreversible"},
		{"destroy databases", "", "", false, Protected, "irreversible"},
		{"delete button in table view", "", "", false, Protected, "irreversible"}, // accepted false hit
		{"delete button label", "", "", false, Standard, "default"},
		{"Drop the users table", "", "", false, Protected, "irreversible"},
		{"Delete the postgres volume", "", "", false, Protected, "irreversible"},
		{"Delete `sub2api-postgres` volume", "", "", false, Protected, "irreversible"},
		{"drop all of the old public.user_tokens table", "", "", false, Protected, "irreversible"},
		{"Delete the button. Update the table.", "", "", false, Standard, "default"},
		{"README and worker.go", "", "", false, Standard, "default"},
		{"embrace change", "", "", false, Standard, "default"},
		{"README typo", "", "", false, Routine, "easy_keyword"},
		{"README and migration", "", "", false, Protected, "hard_keyword"},
		{"update worker", "", "", false, Standard, "default"},
		{"update worker", "security", "", false, Protected, "specialty"},
		{"delete data", "", "", false, Protected, "irreversible"},
		{"update worker", "", "", true, Protected, "failed_attempt"},
		{"migration", "", Balanced, false, Standard, "explicit_preset"},
	} {
		w, why := Difficulty(tc.text, tc.role, tc.pin, tc.failed)
		if w != tc.want || why != tc.reason {
			t.Errorf("%q: %s/%s, want %s/%s", tc.text, w, why, tc.want, tc.reason)
		}
	}
}

func TestClaudeDifficultyTier(t *testing.T) {
	for _, tc := range []struct {
		rule string
		tier Tier
	}{
		{"default", Balanced},
		{"hard_keyword", Balanced},
		{"irreversible", Deep},
		{"failed_attempt", Deep},
	} {
		if got := ClaudeDifficultyTier(Protected, tc.rule); got != tc.tier {
			t.Errorf("%s: got %s, want %s", tc.rule, got, tc.tier)
		}
	}
}
