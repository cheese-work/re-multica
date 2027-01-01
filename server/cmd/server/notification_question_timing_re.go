package main

import (
	"context"
	"os"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	questionTimingDefaultZone     = "Asia/Ho_Chi_Minh"
	questionTimingShadowRecipient = "MULTICA_QUESTION_TIMING_SHADOW_RECIPIENT"
	questionWouldDeliverAt        = "question_would_deliver_at"
)

func defaultQuestionQuietHours(timezone string) service.CheckinQuietHours {
	hours := service.CheckinQuietHours{Enabled: true, Start: "21:00", End: "08:00", Timezone: timezone}
	if !hours.Valid() {
		hours.Timezone = questionTimingDefaultZone
	}
	return hours
}

func nextQuestionDelivery(now time.Time, urgency string, slots []int, quiet service.CheckinQuietHours) time.Time {
	switch urgency {
	case "outage", "data_loss", "security", "runaway_spend":
		return now
	}
	loc, err := time.LoadLocation(quiet.Timezone)
	if err != nil {
		return time.Time{}
	}
	year, month, day := now.In(loc).Date()
	var next time.Time
	for offset := 0; offset <= 2; offset++ {
		for _, minute := range slots {
			candidate := time.Date(year, month, day+offset, minute/60, minute%60, 0, 0, loc)
			if candidate.Before(now) || (!next.IsZero() && !candidate.Before(next)) {
				continue
			}
			if isQuiet, _ := quiet.Boundary(candidate); !isQuiet {
				next = candidate
			}
		}
	}
	return next
}

// Record the projected slot on the existing recipient-scoped row. Cards have
// no trusted urgency field yet, so every observed card uses the ordinary path.
func recordQuestionDeliveryProjection(ctx context.Context, q *db.Queries, params *db.CreateInboxItemParams, now time.Time) {
	recipient := os.Getenv(questionTimingShadowRecipient)
	if recipient == "" || params.RecipientType != "member" || recipient != util.UUIDToString(params.RecipientID) {
		return
	}
	user, err := q.GetUser(ctx, params.RecipientID)
	if err != nil {
		return
	}
	hours := defaultQuestionQuietHours(user.Timezone.String)
	projected := nextQuestionDelivery(now, "", []int{9 * 60, 14 * 60}, hours)
	if !projected.IsZero() {
		params.Details = withDetail(params.Details, questionWouldDeliverAt, projected.UTC().Format(time.RFC3339))
	}
}
