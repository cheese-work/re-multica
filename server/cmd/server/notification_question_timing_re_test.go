package main

import (
	"encoding/json"
	"testing"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestQuestionTimingShadowSchedule(t *testing.T) {
	loc, err := time.LoadLocation(questionTimingDefaultZone)
	if err != nil {
		t.Fatal(err)
	}
	at := func(day, hour, minute int) time.Time {
		return time.Date(2027, 1, day, hour, minute, 0, 0, loc)
	}
	hours := defaultQuestionQuietHours("")
	for _, tc := range []struct {
		name, urgency string
		now, want     time.Time
	}{
		{"wait for morning", "", at(1, 7, 59), at(1, 9, 0)},
		{"bundle boundary", "", at(1, 9, 0), at(1, 9, 0)},
		{"wait for afternoon", "", at(1, 9, 1), at(1, 14, 0)},
		{"overnight", "", at(1, 22, 0), at(2, 9, 0)},
		{"outage", "outage", at(1, 22, 0), at(1, 22, 0)},
		{"data loss", "data_loss", at(1, 22, 0), at(1, 22, 0)},
		{"security", "security", at(1, 22, 0), at(1, 22, 0)},
		{"spend", "runaway_spend", at(1, 22, 0), at(1, 22, 0)},
		{"unknown urgency", "urgent", at(1, 22, 0), at(2, 9, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := nextQuestionDelivery(tc.now, tc.urgency, []int{9 * 60, 14 * 60}, hours)
			if !got.Equal(tc.want) {
				t.Fatalf("would deliver at %v, want %v", got, tc.want)
			}
		})
	}
	if got := nextQuestionDelivery(at(1, 20, 59), "", []int{9 * 60, 21 * 60}, hours); !got.Equal(at(2, 9, 0)) {
		t.Fatalf("21:00 slot is inside the bedtime buffer: %v", got)
	}
	if got := defaultQuestionQuietHours("America/New_York").Timezone; got != "America/New_York" {
		t.Fatalf("stored timezone lost: %s", got)
	}
}

func TestQuestionTimingShadowInbox(t *testing.T) {
	fx := newQuestionFixture(t)
	t.Setenv(questionTimingShadowRecipient, fx.ann)
	issueID := fx.issue(t, nil)
	fx.ask(t, issueID, fx.autopilotRun(t, issueID), memberMention(fx.ann)+" "+memberMention(fx.ben)+" Choose?", nil)
	fx.wantOnlyQuestion(t, issueID, fx.ann, fx.ben)

	for _, tc := range []struct {
		recipient string
		projected bool
	}{{fx.ann, true}, {fx.ben, false}} {
		rows, err := db.New(testPool).ListInboxItems(t.Context(), db.ListInboxItemsParams{
			WorkspaceID: parseUUID(testWorkspaceID), RecipientType: "member",
			RecipientID: parseUUID(tc.recipient), RowLimit: 50,
		})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range rows {
			if row.IssueID != parseUUID(issueID) {
				continue
			}
			found = true
			var details map[string]any
			if err := json.Unmarshal(row.Details, &details); err != nil {
				t.Fatal(err)
			}
			_, projected := details[questionWouldDeliverAt]
			if projected != tc.projected {
				t.Fatalf("wrong projection visibility for %s", tc.recipient)
			}
		}
		if !found {
			t.Fatalf("inbox lost the question for %s", tc.recipient)
		}
	}
}
