package tooloutput

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// savingsSamples are recorded outputs of commands run on this repository, each
// with a line from its middle that an agent would look for.
var savingsSamples = []struct{ name, needle string }{
	{"git-log-stat", `packages/core/api/client.test.ts`}, // git log --stat
	{"code-search", `server/internal/integrations/channel/engine/router_test.go:2370:	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)`}, // grep -rn
	{"file-list", `server/internal/service/source_context_test.go`},                          // git ls-files
	{"test-log", `--- PASS: TestHydrateCodexSkillsNeverWritesThroughAUserSkillLink (0.00s)`}, // go test -v
	{"one-line", `"bot_permission_tooltip_suffix"`},                                          // minified JSON
}

// TestSpoolSavings counts the characters a model receives for each sample:
// (a) no spool, (b) a rule that shows 1,500 characters at each end and a file
// path, (c) this package. "Find" adds the cost of reaching the needle: (b)
// reads the file in pages from the start, or runs grep on it when the agent
// thinks of that, and (c) runs the search its preview names. Run it with -v to
// see the table.
func TestSpoolSavings(t *testing.T) {
	var total [6]int
	t.Logf("%-14s %9s %9s %9s | %9s %9s %9s", "characters", "none", "path", "spool", "path+read", "path+grep", "spool+find")
	for _, sample := range savingsSamples {
		text := readSample(t, sample.name)
		if strings.Count(text, sample.needle) != 1 {
			t.Fatalf("%s: the needle is not unique", sample.name)
		}
		at := utf8.RuneCountInString(text[:strings.Index(text, sample.needle)])
		runes := []rune(text)
		if at < previewRunes || at > len(runes)-previewRunes {
			t.Fatalf("%s: the needle is in the preview", sample.name)
		}

		none := len(runes)
		path := none
		if none > Threshold {
			path = 2*previewRunes + utf8.RuneCountInString("\n[… 100000 characters omitted, full output: /tmp/tool-output/0123456789abcdef0123456789abcdef.txt …]\n")
		}
		pages := path + min((at/MaxReadRunes+1)*MaxReadRunes, none)
		grepped := path
		for i, line := range strings.Split(text, "\n") {
			if strings.Contains(line, sample.needle) {
				lines := strings.Split(text, "\n")
				grepped += utf8.RuneCountInString(strings.Join(lines[max(i-2, 0):min(i+3, len(lines))], "\n"))
			}
		}

		dir := t.TempDir()
		out, _ := Bound(dir, "success", text)
		spool := utf8.RuneCountInString(out.(string))
		found, err := Grep(dir, handleIn(t, out.(string)), sample.needle, false, 2)
		if err != nil || !strings.Contains(found, sample.needle) {
			t.Fatalf("%s: the search missed the needle: %v", sample.name, err)
		}
		find := spool + utf8.RuneCountInString(found)

		row := [6]int{none, path, spool, pages, grepped, find}
		for i, n := range row {
			total[i] += n
		}
		t.Logf("%-14s %9d %9d %9d | %9d %9d %9d", sample.name, none, path, spool, pages, grepped, find)
		if spool > path+300 || find > pages || find*2 > none {
			t.Errorf("%s: the spool costs too much", sample.name)
		}
	}
	t.Logf("%-14s %9d %9d %9d | %9d %9d %9d", "total", total[0], total[1], total[2], total[3], total[4], total[5])
	ratio := func(a, b int) float64 { return float64(a) / float64(b) }
	t.Logf("without a lookup: none/spool %.1f, path/spool %.2f", ratio(total[0], total[2]), ratio(total[1], total[2]))
	t.Logf("with a lookup: none/spool %.1f, path+read/spool %.1f, path+grep/spool %.1f", ratio(total[0], total[5]), ratio(total[3], total[5]), ratio(total[4], total[5]))
}

func readSample(t *testing.T, name string) string {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", name+".txt.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}
