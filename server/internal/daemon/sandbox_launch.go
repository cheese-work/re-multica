package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (d *Daemon) observeSandboxLaunch(ctx context.Context, task Task, provider, path string, opts *agent.ExecOptions) {
	wrapper := rcRunPath(path, provider)
	if wrapper == "" {
		return
	}
	// Old wrappers could pass an unknown extra descriptor to the host CLI.
	// Only the installed launcher that takes ownership may receive the pipe.
	source, err := os.ReadFile(wrapper)
	if err != nil || !bytes.Contains(source, []byte("with rclaunch.take_report() as report:")) {
		return
	}
	opts.SandboxLaunchPath = path
	maintenance := os.Getenv("MULTICA_SANDBOX_PURPOSE") == "host_maintenance"
	opts.OnSandboxLaunch = func(state string) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		report := protocol.SandboxLaunch{State: state, HostMaintenance: state == "off" && maintenance}
		if err := d.client.postJSON(ctx, fmt.Sprintf("/api/daemon/tasks/%s/sandbox-launch", task.ID), report, nil); err != nil {
			d.logger.Warn("save sandbox launch report", "task_id", task.ID, "error", err)
		}
	}
}
