package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/localenv"
)

func TestCloseScreenRequestsBothCapture(t *testing.T) {
	s := &environmentService{detected: []localenv.Environment{{
		Key: "device", IssueID: "issue", TaskID: "task", Kind: localenv.KindAndroidScreen,
	}}}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()

	starts := make(chan time.Time, 2)
	release := make(chan struct{})
	capture := func(ctx context.Context, _ localenv.Environment) ([]byte, error) {
		starts <- time.Now()
		select {
		case <-release:
			return []byte("frame"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	frames := make(chan []byte, 2)
	request := func() { frames <- s.captureScreen(ctx, "issue", "task", "device", capture) }
	go request()
	var first time.Time
	select {
	case first = <-starts:
	case <-ctx.Done():
		t.Fatal("first capture did not start")
	}
	go request()
	close(release)
	for range 2 {
		if frame := <-frames; string(frame) != "frame" {
			t.Fatalf("close request returned %q", frame)
		}
	}
	if elapsed := (<-starts).Sub(first); elapsed < 450*time.Millisecond {
		t.Fatalf("captured again after %s", elapsed)
	}
}
