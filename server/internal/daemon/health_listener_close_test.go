package daemon

import (
	"bytes"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A failed startup closes the health listener before the daemon context is
// cancelled; that is a shutdown, not a server error.
func TestServeHealthDoesNotWarnWhenListenerIsClosed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	d := &Daemon{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	ln.Close()
	d.serveHealth(t.Context(), ln, time.Now())
	if strings.Contains(logs.String(), "health server error") {
		t.Fatalf("closing the listener logged a server error:\n%s", logs.String())
	}
}

func TestDaemonDrainRequiresControlCredential(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	d := &Daemon{logger: slog.Default(), controlToken: "fixture-control"}
	go d.serveHealth(t.Context(), ln, time.Now())
	resp, err := http.Get("http://" + ln.Addr().String() + "/drain")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("drain without control credential: HTTP %d", resp.StatusCode)
	}
}
