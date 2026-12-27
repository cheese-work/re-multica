package main

import "time"

// Advice never changes the requested schedule or writes to JSON stdout.
func wakeupTimerAdvice(body map[string]any, now time.Time) string {
	var delay time.Duration
	switch body["kind"] {
	case "at":
		if seconds, ok := body["after_seconds"].(int64); ok {
			delay = time.Duration(seconds) * time.Second
		}
		if at, ok := body["at"].(string); ok {
			if when, err := time.Parse(time.RFC3339, at); err == nil {
				delay = when.Sub(now)
			}
		}
	case "every":
		if seconds, ok := body["interval_seconds"].(int64); ok {
			delay = time.Duration(seconds) * time.Second
		}
	}
	if delay <= 2*time.Hour {
		return ""
	}
	return "This timer waits over 2h. If waiting for a stored fact, use --until-pr checks|merged|conflicts, --until-deployed ENV, or --until-issue ISSUE instead. Keep a timer only for a time-based task; a later check does not keep delivered, verified work open."
}
