package main

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCITrimLogCapsStdin(t *testing.T) {
	log := strings.Repeat("step ok\n", 20_000) + "--- FAIL: TestX (0.00s)\n" + strings.Repeat("step ok\n", 100)
	var out bytes.Buffer
	ciTrimLogCmd.SetIn(strings.NewReader(log))
	ciTrimLogCmd.SetOut(&out)
	t.Cleanup(func() { ciTrimLogCmd.SetIn(nil); ciTrimLogCmd.SetOut(nil) })
	if err := ciTrimLogCmd.RunE(ciTrimLogCmd, nil); err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCount(out.Bytes()); n > 3001 || !strings.Contains(out.String(), "--- FAIL: TestX") {
		t.Fatalf("summary of %d chars lost the failure or the cap:\n%s", n, out.String())
	}
}
