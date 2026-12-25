package agent

import (
	"encoding/json"
	"testing"
)

// The CLI's own API error text must be told apart from the provider's answers.
func TestClaudeMarksSyntheticMessages(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]bool{"<synthetic>": true, "claude-opus-5-5": false} {
		raw, err := json.Marshal(claudeMessageContent{
			Model:   model,
			Content: []claudeContentBlock{{Type: "text", Text: "API Error: 429"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ch := make(chan Message, 1)
		(&claudeBackend{}).handleAssistant(claudeSDKMessage{Type: "assistant", Message: raw}, ch, map[string]TokenUsage{}, map[string]struct{}{})
		if got := <-ch; got.Synthetic != want {
			t.Errorf("model %q: Synthetic = %v, want %v", model, got.Synthetic, want)
		}
	}
}
