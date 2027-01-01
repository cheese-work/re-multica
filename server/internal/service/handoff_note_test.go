package service

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/util"
)

func TestBoundHandoffNoteKeepsHeadAndTailOnRuneBoundaries(t *testing.T) {
	short := strings.Repeat("a", MaxHandoffNoteBytes)
	if got := BoundHandoffNote(short); got != short {
		t.Fatal("a note at the cap must not change")
	}
	// A three-byte rune at both cuts: a byte slice would split one.
	for _, pad := range []string{"", "x", "xx"} {
		note := pad + "head SHA abc123 " + strings.Repeat("界", 4000) + " next action: rerun the check" + pad
		got := BoundHandoffNote(note)
		if len(got) > MaxHandoffNoteBytes || !utf8.ValidString(got) {
			t.Fatalf("bounded note: %d bytes, valid UTF-8 %v", len(got), utf8.ValidString(got))
		}
		if !strings.HasPrefix(got, pad+"head SHA abc123 ") || !strings.HasSuffix(got, "next action: rerun the check"+pad) || !strings.Contains(got, "omitted") {
			t.Fatalf("bounded note lost its head, tail or omission marker: %q … %q", got[:40], got[len(got)-40:])
		}
	}
}

func TestEnqueueWithHandoffStoresBoundedNote(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	issue, err := svc.Queries.GetIssue(t.Context(), util.MustParseUUID(f.workerIssue))
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.EnqueueTaskForIssueWithHandoff(t.Context(), issue, strings.Repeat("é", 5000), RunActor{UserID: util.MustParseUUID(f.userID)})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := task.HandoffNote.String; len(got) > MaxHandoffNoteBytes || len(got) < MaxHandoffNoteBytes-100 {
		t.Fatalf("stored note = %d bytes, want just under %d", len(got), MaxHandoffNoteBytes)
	}
}
