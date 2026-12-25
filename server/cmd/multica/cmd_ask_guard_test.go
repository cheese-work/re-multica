package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// PATCH replaces settings as a whole: setting the guard must keep the rest.
func TestAddAskGuardModeKeepsOtherSettings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"settings":{"pr_merge_status":"done"}}`))
	}))
	defer srv.Close()

	cmd := &cobra.Command{}
	cmd.Flags().String("ask-guard-mode", "", "")
	body := map[string]any{}
	client := cli.NewAPIClient(srv.URL, "ws", "token")
	if err := addAskGuardMode(context.Background(), cmd, client, "ws", body); err != nil || len(body) != 0 {
		t.Fatalf("without the flag: body %v, err %v", body, err)
	}
	if err := cmd.Flags().Set("ask-guard-mode", "block"); err != nil {
		t.Fatal(err)
	}
	if err := addAskGuardMode(context.Background(), cmd, client, "ws", body); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(body)
	if want := `{"settings":{"ask_guard_mode":"block","pr_merge_status":"done"}}`; string(got) != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}
