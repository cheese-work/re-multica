package ciguard

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// noiseLog returns at least n bytes of marker-free build output.
func noiseLog(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "step %05d: compiled module example.com/pkg%d ok\n", i, i%7)
	}
	return b.String()
}

func assertCapped(t *testing.T, out string, limit int) {
	t.Helper()
	if n := utf8.RuneCountInString(out); n > limit {
		t.Fatalf("summary has %d chars, want at most %d", n, limit)
	}
}

func TestTrimLogCapsHundredKilobytes(t *testing.T) {
	log := noiseLog(100_000) + "--- FAIL: TestLate (0.00s)\n" + noiseLog(5_000)
	if len(log) < 100_000 {
		t.Fatal("fixture is smaller than 100 KB")
	}
	out := TrimLog(log, DefaultMaxChars)
	assertCapped(t, out, 3000)
	if !strings.Contains(out, "--- FAIL: TestLate (0.00s)") {
		t.Fatalf("summary lost the only failure:\n%s", out)
	}
}

func TestTrimLogKeepsEarlyErrorWithContext(t *testing.T) {
	log := "setup\n=== RUN   TestParse\n--- FAIL: TestParse (0.00s)\n    parse_test.go:12: got 1, want 2\n" + noiseLog(100_000)
	out := TrimLog(log, DefaultMaxChars)
	assertCapped(t, out, DefaultMaxChars)
	for _, want := range []string{"=== RUN   TestParse", "--- FAIL: TestParse (0.00s)", "parse_test.go:12: got 1, want 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lost %q:\n%s", want, out)
		}
	}
}

func TestTrimLogKeepsTailWithoutMarkers(t *testing.T) {
	last := "make: *** [Makefile:12: test] exit status 2"
	out := TrimLog(noiseLog(100_000)+last+"\n", DefaultMaxChars)
	assertCapped(t, out, DefaultMaxChars)
	if !strings.Contains(out, last) {
		t.Fatalf("summary lost the log tail:\n%s", out)
	}
	if !strings.Contains(out, "0 of 0 error blocks") {
		t.Fatalf("summary does not report the missing markers:\n%s", out)
	}
}

func TestTrimLogRedactsBeforeCapping(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	// The secret straddles the middle-truncation cut of its long line. A
	// redactor that ran after the cut would no longer see a whole token.
	line := "Error: push rejected " + strings.Repeat("p", 73) + " " + secret + strings.Repeat(" x", 400)
	out := TrimLog(noiseLog(50_000)+line+"\n"+noiseLog(50_000), DefaultMaxChars)
	assertCapped(t, out, DefaultMaxChars)
	if strings.Contains(out, "a1B2a1B2") {
		t.Fatalf("summary leaked part of a secret:\n%s", out)
	}
	if !strings.Contains(out, "Error: push rejected") {
		t.Fatalf("summary lost the error line:\n%s", out)
	}
}

func TestTrimLogRedactsShortLog(t *testing.T) {
	secret := "ghp_" + strings.Repeat("Z9y8", 9)
	out := TrimLog("FAIL: auth\ntoken "+secret+"\n", DefaultMaxChars)
	if strings.Contains(out, secret) || !strings.Contains(out, "FAIL: auth") {
		t.Fatalf("short log not redacted in place:\n%s", out)
	}
}

func TestTrimLogCountsOmittedBlocks(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "filler a %d\n--- FAIL: TestCase%03d (0.00s)\n    case_test.go:%d: boom\nfiller b\nfiller c\n", i, i, i)
	}
	out := TrimLog(b.String(), DefaultMaxChars)
	assertCapped(t, out, DefaultMaxChars)
	m := regexp.MustCompile(`omitted (\d+) of (\d+) error blocks`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("summary has no omission count:\n%s", out)
	}
	omitted, _ := strconv.Atoi(m[1])
	total, _ := strconv.Atoi(m[2])
	shown := map[string]bool{}
	for _, name := range regexp.MustCompile(`TestCase\d{3}`).FindAllString(out, -1) {
		shown[name] = true
	}
	if total != 200 || omitted != total-len(shown) || len(shown) == 0 {
		t.Fatalf("omitted=%d total=%d shown=%d, want total 200 and omitted = total - shown", omitted, total, len(shown))
	}
}

func TestTrimLogIsDeterministic(t *testing.T) {
	log := noiseLog(40_000) + "panic: boom\n" + noiseLog(40_000)
	if TrimLog(log, 1000) != TrimLog(log, 1000) {
		t.Fatal("same input gave different summaries")
	}
	assertCapped(t, TrimLog(log, 1000), 1000)
}

// One merged block larger than the budget must not swallow the whole summary.
func TestTrimLogKeepsFirstErrorAndTailWhenOneBlockIsTooLarge(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "Error %02d: %s\n", i, strings.Repeat("x", 90))
	}
	out := TrimLog(b.String(), DefaultMaxChars)
	assertCapped(t, out, DefaultMaxChars)
	for _, want := range []string{"Error 00:", "Error 39:", "omitted 0 of 1 error blocks"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lost %q:\n%s", want, out)
		}
	}
}
