package metrics

import "github.com/prometheus/client_golang/prometheus"

// RunAdmissionDeclined counts agent runs that workspace run admission declined
// (RC-329). The only label is the fixed reason code.
var RunAdmissionDeclined = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "multica_run_admission_declined_total",
	Help: "Agent runs declined by workspace run admission, by reason.",
}, []string{"reason"})

// ReviewCI counts delayed review requests and observed red-head overrides.
var ReviewCI = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "multica_review_ci_total",
	Help: "Pull request review claims delayed or explicitly started with red CI.",
}, []string{"outcome"})

var QueueWaitReasonMissing = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "multica_queued_run_missing_wait_reason_observations_total",
	Help: "Visible queued run observations in task snapshots without a stored task wait reason.",
})
