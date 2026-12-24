package metrics

import (
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

type daemonResourceSample struct {
	at     time.Time
	values protocol.Resources
}

// daemonResources exposes the latest resource sample of each daemon.
type daemonResources struct {
	mu      sync.Mutex
	samples map[string]daemonResourceSample
}

// RecordDaemonResources stores a sample under daemonID, which comes from the
// authorized runtime and never from the heartbeat body.
func (m *BusinessMetrics) RecordDaemonResources(daemonID string, values protocol.Resources) {
	// A daemon ID that is not a UUID is a hostname, which can hold a name.
	if m == nil || len(values) == 0 || uuid.Validate(daemonID) != nil {
		return
	}
	r := &m.daemonResources
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := r.samples[daemonID]; known || len(r.samples) < 500 {
		r.samples[daemonID] = daemonResourceSample{time.Now(), values}
	}
}

// Describe sends nothing: the series depend on what each daemon measures.
func (r *daemonResources) Describe(chan<- *prometheus.Desc) {}

func (r *daemonResources) Collect(ch chan<- prometheus.Metric) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, s := range r.samples {
		if time.Since(s.at) > 10*time.Minute {
			delete(r.samples, id) // a silent daemon must not look current
			continue
		}
		for name, help := range protocol.ResourceGauges {
			kind := prometheus.GaugeValue
			if strings.HasSuffix(name, "_total") {
				kind = prometheus.CounterValue
			}
			if v, ok := s.values[name]; ok && v >= 0 {
				ch <- prometheus.MustNewConstMetric(prometheus.NewDesc("multica_daemon_"+name, help, []string{"daemon"}, nil), kind, v, id)
			}
		}
	}
}
