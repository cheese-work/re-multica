package daemon

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
	"golang.org/x/sys/unix"
)

func init() {
	sampleDarwinMemory = func(ctx context.Context, values protocol.Resources) {
		total, err := unix.SysctlUint64("hw.memsize")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, "/usr/bin/vm_stat").Output()
		if err != nil {
			return
		}
		var pageSize, available uint64
		if _, err := fmt.Sscanf(string(output), "Mach Virtual Memory Statistics: (page size of %d bytes)", &pageSize); err != nil {
			return
		}
		var freeFound bool
		for line := range strings.Lines(string(output)) {
			name, value, _ := strings.Cut(line, ":")
			switch name {
			case "Pages free", "Pages inactive", "Pages speculative":
				var pages uint64
				if _, err := fmt.Sscan(value, &pages); err != nil {
					return
				}
				freeFound = freeFound || name == "Pages free"
				available += pages * pageSize
			}
		}
		if freeFound && available <= total {
			values["host_memory_total_bytes"], values["host_memory_available_bytes"] = float64(total), float64(available)
		}
	}
}
