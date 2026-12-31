package daemon

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func sampleGPU(ctx context.Context, values protocol.Resources, executable string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable,
		"--query-gpu=utilization.gpu,memory.used,memory.total,temperature.gpu", "--format=csv,noheader,nounits")
	cmd.WaitDelay = time.Second
	data, err := cmd.Output()
	if err != nil {
		return
	}
	var count, utilisation, used, total, hottest float64
	for line := range strings.Lines(string(data)) {
		columns := strings.Split(line, ",")
		if len(columns) != 4 {
			return
		}
		var metrics [4]float64
		for i, column := range columns {
			value, err := strconv.ParseUint(strings.TrimSpace(column), 10, 32)
			if err != nil {
				return
			}
			metrics[i] = float64(value)
		}
		count++
		utilisation += metrics[0]
		used += metrics[1]
		total += metrics[2]
		hottest = max(hottest, metrics[3])
	}
	if count > 0 && total > 0 {
		values[protocol.HostGPUPercent] = utilisation / count
		values[protocol.HostGPUUsed], values[protocol.HostGPUTotal] = used*(1<<20), total*(1<<20)
		values[protocol.HostGPUTemperature] = hottest
	}
}
