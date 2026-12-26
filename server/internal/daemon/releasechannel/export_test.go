//go:build unix

package releasechannel

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// StalledFixture is an installation whose channel has been staged from once, and
// the release it approves.
func StalledFixture(t *testing.T) (Config, string) {
	f := newFixture(t)
	f.publish()
	if _, _, err := f.stage(); err != nil {
		t.Fatal(err)
	}
	return f.cfg, string(f.binary)
}

// StallDownload starts a Stage whose download waits for release.
func StallDownload(t *testing.T, cfg *Config) (release func(), result <-chan error) {
	stalled, gate, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	own := *cfg
	own.Transport = stallArtifact(cfg.Transport, stalled, gate)
	go func() {
		_, _, err := Stage(context.Background(), own)
		done <- err
	}()
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	select {
	case <-stalled:
	case <-time.After(5 * time.Second):
		t.Fatal("Stage never asked for the artifact")
	}
	return release, done
}

// stallArtifact holds the first artifact request until gate closes.
func stallArtifact(next http.RoundTripper, stalled, gate chan struct{}) http.RoundTripper {
	var once sync.Once
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			once.Do(func() { close(stalled); <-gate })
		}
		return next.RoundTrip(r)
	})
}
