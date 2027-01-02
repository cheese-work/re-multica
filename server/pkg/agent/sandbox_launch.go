package agent

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"time"
)

const SandboxReportEnv = "MULTICA_SANDBOX_REPORT_FD"

type sandboxLaunch struct {
	done  chan struct{}
	state string
}

func (launch *sandboxLaunch) reportTo(report func(string)) {
	if launch == nil || report == nil {
		return
	}
	go func() {
		<-launch.done
		if launch.state != "" {
			report(launch.state)
		}
	}()
}

func startReportedRuntime(cmd *exec.Cmd, logger *slog.Logger, opts ExecOptions) (*sandboxLaunch, error) {
	if runtime.GOOS != "linux" || opts.OnSandboxLaunch == nil || cmd.Path != opts.SandboxLaunchPath {
		return nil, startOwnedProcessTree(cmd, logger)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		logger.Warn("open sandbox launch report pipe", "error", err)
		return nil, startOwnedProcessTree(cmd, logger)
	}
	defer writer.Close()
	cmd.Env = append(cmd.Environ(), SandboxReportEnv+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, writer)
	if err := startOwnedProcessTree(cmd, logger); err != nil {
		reader.Close()
		return nil, err
	}
	launch := &sandboxLaunch{done: make(chan struct{})}
	go func() {
		defer reader.Close()
		launch.state = readSandboxLaunch(reader)
		close(launch.done)
	}()
	launch.reportTo(opts.OnSandboxLaunch)
	return launch, nil
}

func readSandboxLaunch(reader *os.File) string {
	if err := reader.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(reader, 5))
	if err == nil {
		switch string(data) {
		case "on\n":
			return "on"
		case "off\n":
			return "off"
		}
	}
	return ""
}
