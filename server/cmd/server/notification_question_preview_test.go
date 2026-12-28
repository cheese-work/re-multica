package main

import (
	"encoding/json"
	"testing"
)

func TestAgentQuestionPreviewDetails(t *testing.T) {
	for _, tc := range []struct{ name, payload, title, recommendation, count string }{
		{"one", `{"questions":[{"title":"Approve?","options":[{"label":"No"},{"label":"Yes","recommended":true}]}]}`, "Approve?", "Yes", "1"},
		{"several", `{"questions":[{"title":"Scope?"},{"title":"Timing?"}]}`, "Scope?", "", "2"},
		{"no recommendation", `{"questions":[{"title":"Scope?","options":[{"label":"All"}]}]}`, "Scope?", "", "1"},
		{"old", `null`, "", "", ""},
		{"empty", `{"questions":[]}`, "", "", ""},
		{"invalid", `{`, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := agentQuestionPreviewDetails([]byte(`{"comment_id":"keep-me"}`), []byte(tc.payload))
			var details map[string]string
			if err := json.Unmarshal(got, &details); err != nil {
				t.Fatal(err)
			}
			if details["comment_id"] != "keep-me" || details["question_title"] != tc.title || details["question_recommendation"] != tc.recommendation || details["question_count"] != tc.count {
				t.Fatalf("unexpected details: %s", got)
			}
		})
	}
}
