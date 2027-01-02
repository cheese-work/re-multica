package handler

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

func TestRequiredReviewCIFailure(t *testing.T) {
	required := []reviewCheck{{Name: "backend", AppID: 42}}
	for _, tt := range []struct {
		name, status, conclusion string
		app                      int64
		want                     bool
	}{
		{"RC-1469 red required check", "completed", "failure", 42, true},
		{"cancelled", "completed", "cancelled", 42, true},
		{"pending", "in_progress", "", 42, false},
		{"green", "completed", "success", 42, false},
		{"wrong app", "completed", "failure", 9, false},
		{"unknown conclusion", "completed", "", 42, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			check := ghsnapshot.CheckContext{Name: "backend", AppID: tt.app, Status: tt.status, Conclusion: tt.conclusion}
			optional := ghsnapshot.CheckContext{Name: "lint", Status: "completed", Conclusion: "failure"}
			if got := failedRequiredReviewCI([]ghsnapshot.CheckContext{optional, check}, required); got != tt.want {
				t.Fatalf("required CI failed = %t, want %t", got, tt.want)
			}
		})
	}
}
