package agent

import (
	"io"
	"os"
	"strings"
)

// IsGuardShim reports whether path is a task gh or wait guard shim written by
// any daemon (daemon.guardShims). Nothing that looks for a real tool may pick
// one: the variable naming the guard directory can be stripped or stale, and a
// PATH can hold several guard directories, so the file itself is checked.
// Picking a shim makes it run itself until the host is out of processes.
func IsGuardShim(path string) bool {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	// A shim is one command around one executable path, well under 8 KiB.
	head, err := io.ReadAll(io.LimitReader(f, 8<<10))
	if err != nil {
		return false
	}
	switch body := string(head); {
	case strings.HasPrefix(body, "#!/bin/sh\nexec '"):
		return strings.Contains(body, "' gh-guard -- ") || strings.Contains(body, "' wait-guard -- ")
	case strings.HasPrefix(body, `@"`):
		return strings.Contains(body, `" gh-guard -- `)
	}
	return false
}
