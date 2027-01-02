package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/daemon/localenv"
	"github.com/multica-ai/multica/server/pkg/protocol"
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

func TestEnvironmentScreenReportsResultWithClockSkew(t *testing.T) {
	requestID := uuid.NewString()
	posted := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted <- r.Method + " " + r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	d := &Daemon{client: NewClient(server.URL), environments: &environmentService{detector: localenv.NewDetector(nil)}}
	deadline := time.Now().Add(protocol.ScreenRequestTimeout + 2*time.Second)
	hint := "screen/" + requestID + "/issue/task/device/" + strconv.FormatInt(deadline.UnixMilli(), 10)
	d.handleEnvironmentScreen(t.Context(), "runtime", hint)
	select {
	case got := <-posted:
		if want := "POST /api/daemon/runtimes/runtime/environment-screen/" + requestID; got != want {
			t.Fatalf("request = %q, want %q", got, want)
		}
	default:
		t.Fatal("no result reported for the screen request")
	}
}
