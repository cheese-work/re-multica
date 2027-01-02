package service

import (
	"math"
	"time"
)

const (
	saverEnterPercent = 15
	saverExitPercent  = 25
	// Match the passive quota connector's freshness budget.
	saverReadingMaxAge = time.Hour
)

type providerSaverDecision struct {
	PercentLeft   *float64  `json:"percent_left"`
	ObservedAt    time.Time `json:"observed_at,omitzero"`
	EarliestReset time.Time `json:"earliest_reset,omitzero"`
	Known         int       `json:"known"`
	Unknown       int       `json:"unknown"`
	Decision      string    `json:"decision"`
	Reason        string    `json:"reason"`
	Saver         bool      `json:"saver"`

	// Persist the confirmation state with each decision so a server restart
	// cannot count the same cached upstream reading again.
	Pending       bool      `json:"pending,omitempty"`
	LastReadingAt time.Time `json:"last_reading_at,omitzero"`
	SaverReset    time.Time `json:"saver_reset_at,omitzero"`

	blockingReset time.Time // computed from this tick only
}

type saverAccountQuota struct {
	tightest       *saverWindowQuota
	earliestReset  time.Time
	latestLowReset time.Time
	observedAt     time.Time
	nextReset      time.Time
}

type saverWindowQuota struct {
	left     float64
	observed time.Time
	reset    time.Time
}

func providerSaverDecisions(previous map[string]providerSaverDecision, rows []map[string]any, now time.Time, readFailed bool) map[string]providerSaverDecision {
	accounts := map[string]map[int64]saverAccountQuota{"anthropic": {}, "openai": {}}
	for _, row := range rows {
		platform, _ := row["platform"].(string)
		pool := accounts[platform]
		id, _ := row["account_id"].(int64)
		if pool == nil || id <= 0 {
			continue
		}
		account := pool[id]
		account.read(row, now)
		pool[id] = account
	}
	return map[string]providerSaverDecision{
		"claude": summarizeSaverQuota(accounts["anthropic"]).advance(previous["claude"], now, readFailed),
		"codex":  summarizeSaverQuota(accounts["openai"]).advance(previous["codex"], now, readFailed),
	}
}

func (account *saverAccountQuota) read(row map[string]any, now time.Time) {
	window, _ := row["window"].(string)
	observed, reset := burnTime(row, "observed_at"), burnTime(row, "resets_at")
	if observed.After(account.observedAt) {
		account.observedAt = observed
	}
	if reset.After(now) {
		account.nextReset = earliestSaverReset(account.nextReset, reset)
	}
	used, valid := row["used_percent"].(float64)
	if !valid || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || observed.IsZero() || observed.After(now) ||
		now.Sub(observed) > saverReadingMaxAge || !reset.After(now) || burnWindows[window] == 0 {
		return
	}
	reading := saverWindowQuota{left: max(100-used, 0), observed: observed, reset: reset}
	account.earliestReset = earliestSaverReset(account.earliestReset, reset)
	if reading.left < saverEnterPercent && reset.After(account.latestLowReset) {
		account.latestLowReset = reset
	}
	best := account.tightest
	if best == nil || reading.left < best.left || (reading.left == best.left &&
		(reset.Before(best.reset) || (reset.Equal(best.reset) && observed.After(best.observed)))) {
		account.tightest = &reading
	}
}

func earliestSaverReset(first, second time.Time) time.Time {
	if first.IsZero() || (!second.IsZero() && second.Before(first)) {
		return second
	}
	return first
}

func summarizeSaverQuota(accounts map[int64]saverAccountQuota) providerSaverDecision {
	var result providerSaverDecision
	var latestObservation, earliestReset time.Time
	for _, account := range accounts {
		window := account.tightest
		if window == nil {
			result.Unknown++
			if account.observedAt.After(latestObservation) {
				latestObservation = account.observedAt
			}
			earliestReset = earliestSaverReset(earliestReset, account.nextReset)
			continue
		}
		result.Known++
		result.EarliestReset = earliestSaverReset(result.EarliestReset, account.earliestReset)
		// An account cannot recover until all its low windows reset. The
		// provider can recover as soon as any account does.
		recovery := account.latestLowReset
		if recovery.IsZero() {
			recovery = window.reset
		}
		result.blockingReset = earliestSaverReset(result.blockingReset, recovery)
		// For tied accounts, use the newest observation.
		if result.PercentLeft == nil || window.left > *result.PercentLeft ||
			(window.left == *result.PercentLeft && window.observed.After(result.ObservedAt)) {
			result.PercentLeft = &window.left
			result.ObservedAt = window.observed
		}
	}
	if result.Known == 0 {
		result.ObservedAt, result.EarliestReset = latestObservation, earliestReset
	}
	return result
}

func (next providerSaverDecision) advance(previous providerSaverDecision, now time.Time, readFailed bool) providerSaverDecision {
	next.LastReadingAt = previous.LastReadingAt
	next.Saver, next.SaverReset = previous.Saver, previous.SaverReset
	fresh := next.PercentLeft != nil && next.ObservedAt.After(previous.LastReadingAt)
	if fresh {
		next.LastReadingAt = next.ObservedAt
	}
	if previous.Saver && !fresh && !previous.SaverReset.After(now) {
		next.Saver, next.SaverReset = false, time.Time{}
		next.Decision, next.Reason = "would_end_saver", "reset_passed"
		return next
	}
	if next.PercentLeft == nil {
		next.Decision, next.Reason = "unknown", "no_fresh_reading"
		if readFailed {
			next.Reason = "read_failed"
		} else if next.Unknown == 0 {
			next.Reason = "no_accounts"
		}
		return next
	}

	next.Decision, next.Reason = "normal", "within_threshold"
	if next.Saver {
		next.Decision = "saver"
	}
	low, recovered := *next.PercentLeft < saverEnterPercent, *next.PercentLeft > saverExitPercent
	if !next.Saver && recovered {
		next.Reason = "above_exit_threshold"
	}
	if next.Saver && fresh && low {
		// A new low reading can still support saver after an older window reset.
		next.SaverReset = next.blockingReset
	}
	qualifying := (!next.Saver && low) || (next.Saver && recovered)
	if !qualifying {
		return next
	}
	pending := previous.Pending && previous.EarliestReset.After(now) &&
		now.Sub(previous.LastReadingAt) <= saverReadingMaxAge
	if !fresh {
		next.Pending = pending && next.ObservedAt.Equal(previous.LastReadingAt)
		next.Reason = "repeated_reading"
		return next
	}
	if !pending {
		next.Pending = true
		next.Reason = "confirm_low"
		if next.Saver {
			next.Reason = "confirm_recovery"
		}
		return next
	}
	next.Saver = !next.Saver
	if next.Saver {
		next.Decision, next.Reason, next.SaverReset = "would_start_saver", "confirmed_low", next.blockingReset
	} else {
		next.Decision, next.Reason, next.SaverReset = "would_end_saver", "confirmed_recovery", time.Time{}
	}
	return next
}
