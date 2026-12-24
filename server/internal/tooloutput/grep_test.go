package tooloutput

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func saved(t *testing.T, text string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	handle, err := save(dir, text)
	if err != nil {
		t.Fatal(err)
	}
	return dir, handle
}

func grep(t *testing.T, text, pattern string, regex bool, context int) string {
	t.Helper()
	dir, handle := saved(t, text)
	out, err := Grep(dir, handle, pattern, regex, context)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func numbered(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "row %d\n", i)
	}
	return b.String()
}

func TestGrepPrintsNumberedLinesWithContext(t *testing.T) {
	got := grep(t, numbered(5000), "row 2500", false, 1)
	want := "[1 of 5000 lines match]\n2499-row 2499\n2500:row 2500\n2501-row 2501\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// Overlapping context is printed once, and a gap is marked.
	got = grep(t, "a\nhit\nb\nhit\nc\nd\ne\nf\nhit", "hit", false, 1)
	want = "[3 of 9 lines match]\n1-a\n2:hit\n3-b\n4:hit\n5-c\n--\n8-f\n9:hit\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestGrepIsLiteralUnlessAsked(t *testing.T) {
	text := "f(x) = 1\nfx = 2\n"
	if got := grep(t, text, "f(x)", false, 0); !strings.Contains(got, "1:f(x)") || strings.Contains(got, "2:") {
		t.Fatalf("literal: %q", got)
	}
	if got := grep(t, text, "^F(X)", false, 0); got != "[0 of 2 lines match]\n" {
		t.Fatalf("no match: %q", got)
	}
	if got := grep(t, text, "(?i)^F(X)", true, 0); !strings.Contains(got, "2:fx") || strings.Contains(got, "1:f") {
		t.Fatalf("regex: %q", got)
	}
}

func TestGrepRefusesUnsafeRequests(t *testing.T) {
	dir, handle := saved(t, "text")
	for name, pattern := range map[string]string{
		"empty": "", "invalid": "(", "too long": strings.Repeat("a", maxPatternRunes+1), "too many repeats": "(a{1000}){1000}",
	} {
		if out, err := Grep(dir, handle, pattern, true, 0); err == nil {
			t.Errorf("%s: %q", name, out)
		}
	}
	// A search finds what a read finds: only this directory's handles.
	for _, bad := range []struct{ dir, handle string }{{t.TempDir(), handle}, {dir, "../" + handle}, {"", handle}} {
		if out, err := Grep(bad.dir, bad.handle, "text", false, 0); err == nil {
			t.Errorf("Grep(%q, %q) = %q", bad.dir, bad.handle, out)
		}
	}
}

// A search never brings back the volume the spool kept out: many matches stop
// at the limit and say where to go on, and a long line shows only the part
// around its match with the offset to read more from.
func TestGrepOutputIsBounded(t *testing.T) {
	out := grep(t, numbered(50000), "row", false, 3)
	if n := utf8.RuneCountInString(out); n > MaxReadRunes || !strings.Contains(out, "[50000 of 50000 lines match]") || !strings.Contains(out, "narrow the pattern") {
		t.Fatalf("%d characters ending in %q", n, out[len(out)-200:])
	}

	text := "first\n" + strings.Repeat("界", 100000) + "NEEDLE" + strings.Repeat("y", 100000)
	dir, handle := saved(t, text)
	out, err := Grep(dir, handle, "NEEDLE", false, 0)
	if err != nil || utf8.RuneCountInString(out) > 1000 || !strings.Contains(out, "界NEEDLEy") {
		t.Fatalf("%d characters: %.300q, %v", utf8.RuneCountInString(out), out, err)
	}
	at := regexp.MustCompile(`match at --offset (\d+)`).FindStringSubmatch(out)
	if at == nil {
		t.Fatalf("no offset in %.300q", out)
	}
	var offset int
	fmt.Sscan(at[1], &offset)
	if found, _, err := Read(dir, handle, offset, 6); err != nil || found != "NEEDLE" {
		t.Fatalf("offset %d reads %q, %v", offset, found, err)
	}
}

func TestPreviewNamesTheSearch(t *testing.T) {
	got, _ := Bound(t.TempDir(), "success", numbered(5000))
	if text := got.(string); !strings.Contains(text, "tool-output read "+handleIn(t, text)+` --grep "text"`) {
		t.Fatalf("preview = %.500q", text)
	}
}
