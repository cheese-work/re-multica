package handler

import (
	"encoding/json"
	"testing"
)

func TestRestrictedTaskResponseWithholdsRunPreset(t *testing.T) {
	out, err := json.Marshal(restrictedTaskResponse(AgentTaskResponse{ID: "t", Preset: &TaskPresetData{Tier: "deep", Effort: "high"}}))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(out, &row); err != nil {
		t.Fatal(err)
	}
	if got, ok := row["preset"]; ok {
		t.Fatalf("restricted row carries preset %v", got)
	}
}
