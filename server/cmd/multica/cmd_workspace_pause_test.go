package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestBuildDispatchPause(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		flags map[string]string
		until any
		fails bool
	}{
		{name: "open ended"},
		{name: "for", flags: map[string]string{"for": "2h"}, until: "2030-01-01T02:00:00Z"},
		{name: "until", flags: map[string]string{"until": "2030-01-01T09:00:00+07:00"}, until: "2030-01-01T02:00:00Z"},
		{name: "both", flags: map[string]string{"for": "2h", "until": "2030-01-02T00:00:00Z"}, fails: true},
		{name: "zero for", flags: map[string]string{"for": "0s"}, fails: true},
		{name: "negative for", flags: map[string]string{"for": "-1h"}, fails: true},
		{name: "past until", flags: map[string]string{"until": "2029-12-31T00:00:00Z"}, fails: true},
		{name: "bad until", flags: map[string]string{"until": "tomorrow"}, fails: true},
	} {
		cmd := &cobra.Command{}
		addDispatchPauseFlags(cmd)
		for k, v := range tc.flags {
			if err := cmd.Flags().Set(k, v); err != nil {
				t.Fatal(err)
			}
		}
		got, err := buildDispatchPause(cmd, now)
		if (err != nil) != tc.fails {
			t.Fatalf("%s: err = %v", tc.name, err)
		}
		if !tc.fails && (got["paused"] != true || got["paused_until"] != tc.until) {
			t.Fatalf("%s: got %v", tc.name, got)
		}
	}
}

// PATCH replaces settings as a whole: pause and resume must keep the rest.
func TestSetDispatchPauseKeepsOtherSettings(t *testing.T) {
	stored := `{"settings":{"other":9007199254740993,"dispatch":{"wip_cap":2,"paused":true,"paused_until":"2030-01-01T00:00:00Z"}}}`
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			sent = string(b)
		}
		_, _ = w.Write([]byte(stored))
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_TOKEN", "token")
	t.Setenv("HOME", t.TempDir())
	id := []string{"11111111-1111-1111-1111-111111111111"}

	if err := setDispatchPause(testCmd(), id, map[string]any{"paused": true, "paused_reason": "why"}); err != nil {
		t.Fatal(err)
	}
	if want := `{"settings":{"dispatch":{"paused":true,"paused_reason":"why","wip_cap":2},"other":9007199254740993}}`; sent != want {
		t.Fatalf("pause body = %s, want %s", sent, want)
	}
	if err := setDispatchPause(testCmd(), id, nil); err != nil {
		t.Fatal(err)
	}
	if want := `{"settings":{"dispatch":{"wip_cap":2},"other":9007199254740993}}`; sent != want {
		t.Fatalf("resume body = %s, want %s", sent, want)
	}

	// The server refuses every run on a value it cannot read; resume clears it.
	stored = `{"settings":{"other":1,"dispatch":"paused"}}`
	if err := setDispatchPause(testCmd(), id, nil); err != nil {
		t.Fatal(err)
	}
	if want := `{"settings":{"other":1}}`; sent != want {
		t.Fatalf("resume body on a malformed dispatch = %s, want %s", sent, want)
	}
}
