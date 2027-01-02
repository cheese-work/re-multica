//go:build unix

package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestSampleGPU(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         bool
	}{
		{"multiple cards", "printf '60, 2048, 4096, 54\n40, 1024, 8192, 62\n'", true},
		{"unavailable", "exit 1", false},
		{"invalid output", "printf 'N/A, 1024, 8192, 62\n'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := filepath.Join(t.TempDir(), "gpu-sample")
			if err := os.WriteFile(command, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			gauges := protocol.Resources{}
			sampleGPU(t.Context(), gauges, command)
			if !tc.want {
				if len(gauges) != 0 {
					t.Fatalf("failed probe produced gauges %v", gauges)
				}
				return
			}
			if gauges[protocol.HostGPUPercent] != 50 || gauges[protocol.HostGPUUsed] != 3072*(1<<20) ||
				gauges[protocol.HostGPUTotal] != 12288*(1<<20) || gauges[protocol.HostGPUTemperature] != 62 {
				t.Fatalf("unexpected GPU gauges: %v", gauges)
			}
		})
	}
}
