//go:build unix

package releasechannel

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// StallPoints are the places where a Stage waits on something outside this host's state.
var StallPoints = []string{"policy fetch", "download", "probe"}

// StalledFixture is an installation whose channel has been staged from once, and
// the release it approves. Its probe waits while the hold file exists.
func StalledFixture(t *testing.T) (Config, string) {
	f := newFixture(t)
	hold := holdFile(f.cfg)
	f.binary = []byte("#!/bin/sh\nif [ -e '" + hold + "' ]; then : >'" + hold + ".reached'; while [ -e '" + hold + "' ]; do sleep 0.05; done; fi\n" +
		"echo 'multica 1.3.0'\n")
	f.cfg.ProbeTimeout = maxProbeTimeout // outlasts the rollback that must not wait for it
	f.publish()
	if _, _, err := f.stage(); err != nil {
		t.Fatal(err)
	}
	return f.cfg, string(f.binary)
}

func holdFile(cfg Config) string { return filepath.Join(filepath.Dir(cfg.StateDir), "hold") }

// Stall starts a Stage that waits at point until release.
func Stall(t *testing.T, cfg Config, point string) (release func(), result <-chan error) {
	stalled, gate, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	hold, open := holdFile(cfg), func() { close(gate) }
	switch point {
	case "policy fetch":
		cfg.Transport = stallRequest(cfg.Transport, ".json", stalled, gate)
	case "download":
		cfg.Transport = stallRequest(cfg.Transport, ".tar.gz", stalled, gate)
	case "probe":
		if err := os.WriteFile(hold, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		open = func() { os.Remove(hold) }
	}
	go func() {
		_, _, err := Stage(context.Background(), cfg)
		done <- err
	}()
	release = sync.OnceFunc(open)
	t.Cleanup(release)
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(hold + ".reached"); err == nil {
			return release, done
		}
		select {
		case <-stalled:
			return release, done
		case <-deadline:
			t.Fatalf("Stage never reached the %s", point)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// stallRequest holds the first request for a path with this suffix until gate closes.
func stallRequest(next http.RoundTripper, suffix string, stalled, gate chan struct{}) http.RoundTripper {
	var once sync.Once
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, suffix) {
			once.Do(func() { close(stalled); <-gate })
		}
		return next.RoundTrip(r)
	})
}
