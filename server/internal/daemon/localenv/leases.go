package localenv

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/prometheus/procfs"
)

type previewProcessIdentity struct {
	BootID       string `json:"boot_id"`
	PIDNamespace string `json:"pid_namespace"`
	StartTicks   uint64 `json:"start_ticks"`
}

type previewProcess struct {
	Identity   previewProcessIdentity
	RSSBytes   int
	CPUSeconds float64
}

func inspectPreviewProcess(pid int) *previewProcess {
	if runtime.GOOS != "linux" || pid <= 1 {
		return nil
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	bootID := strings.TrimSpace(string(boot))
	if err != nil || bootID == "" {
		return nil
	}
	namespace, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return nil
	}
	p, err := procfs.NewProc(pid)
	if err != nil {
		return nil
	}
	stat, err := p.Stat()
	if err != nil || stat.PID != pid || stat.Starttime == 0 || stat.State == "Z" || stat.State == "X" {
		return nil
	}
	return &previewProcess{
		Identity:   previewProcessIdentity{BootID: bootID, PIDNamespace: namespace, StartTicks: stat.Starttime},
		RSSBytes:   stat.ResidentMemory(),
		CPUSeconds: stat.CPUTime(),
	}
}

// PreviewLeaseAudit describes a declared environment's recorded leader. The
// counters describe that process alone. The audit does not price its tree or
// the checkout, which has its own retention and cleanup rules.
type PreviewLeaseAudit struct {
	ID               string    `json:"lease_id"`
	TaskID           string    `json:"task_id"`
	IssueID          string    `json:"issue_id"`
	Kind             string    `json:"kind"`
	ExpiresAt        time.Time `json:"expires_at"`
	Decision         string    `json:"decision"`
	LeaderRSSBytes   *int      `json:"leader_rss_bytes,omitempty"`
	LeaderCPUSeconds *float64  `json:"leader_cpu_seconds,omitempty"`
}

// AuditPreviewLeases reads environment state without adopting processes or
// running lifecycle hooks. Legacy state without launch identity is unverified.
func AuditPreviewLeases(stateDir string, now time.Time) ([]PreviewLeaseAudit, error) {
	if runtime.GOOS != "linux" {
		return nil, ErrUnsupported
	}
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	dirs, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var records []record
	pidClaims := make(map[int]int)
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		path := filepath.Join(dir.Name(), stateFile)
		data, err := root.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var rec record
		if err := json.Unmarshal(data, &rec); err != nil {
			return nil, fmt.Errorf("parse environment state %q: %w", dir.Name(), err)
		}
		if rec.ID != dir.Name() {
			return nil, fmt.Errorf("environment state %q has mismatched lease ID", dir.Name())
		}
		if rec.EndedAt != nil || rec.State == StateExited || rec.State == StateStopped {
			continue
		}
		records = append(records, rec)
		pidClaims[rec.PID]++
	}

	rows := make([]PreviewLeaseAudit, 0, len(records))
	for _, rec := range records {
		row := PreviewLeaseAudit{
			ID: rec.ID, TaskID: rec.TaskID, IssueID: rec.IssueID, Kind: KindServer,
			ExpiresAt: rec.ExpiresAt, Decision: "unverified",
		}
		switch {
		case (rec.State != StateRunning && rec.State != StateStarting) ||
			rec.TaskID == "" || rec.IssueID == "" || rec.WorkspaceID == "" || rec.ExpiresAt.IsZero():
		case now.Before(rec.ExpiresAt):
			row.Decision = "retained"
		case rec.Process != nil && pidClaims[rec.PID] == 1:
			if process := inspectPreviewProcess(rec.PID); process != nil && process.Identity == *rec.Process {
				row.Decision = "would_stop_leader"
				row.LeaderRSSBytes = &process.RSSBytes
				row.LeaderCPUSeconds = &process.CPUSeconds
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}
