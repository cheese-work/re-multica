package agentquestion

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHoldsStep(t *testing.T) {
	raw := []byte(`{"holds_step":"  preview  ","questions":[{"id":"scope","title":"Scope?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}]}`)
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	p, err := Normalize(p)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(p)
	if !strings.Contains(string(out), `"holds_step":"preview"`) {
		t.Fatal("holds_step lost")
	}
	if !strings.Contains(RenderQuestion(p), "Only this step waits: preview") {
		t.Fatal("waiting step invisible")
	}
}
