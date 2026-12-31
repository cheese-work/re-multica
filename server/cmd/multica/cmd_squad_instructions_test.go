package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestRunSquadGetDistinguishesHiddenInstructions(t *testing.T) {
	for _, hidden := range []bool{true, false} {
		name := "empty"
		if hidden {
			name = "hidden"
		}
		t.Run(name, func(t *testing.T) {
			squadTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "squad-123", "instructions": "", "instructions_redacted": hidden,
				})
			})
			cmd := newSquadTestCmd("get", map[string]string{"output": "table"})
			out, err := captureStdout(t, func() error { return runSquadGet(cmd, []string{"squad-123"}) })
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "Instructions: [hidden by permissions]") != hidden {
				t.Fatalf("squad get output = %q, hidden = %t", out, hidden)
			}
		})
	}
}
