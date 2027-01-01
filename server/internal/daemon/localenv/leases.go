package localenv

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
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
	Identity  previewProcessIdentity
	SessionID int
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
	stat, ok := liveProcessStat(p)
	if !ok {
		return nil
	}
	return &previewProcess{
		Identity:  previewProcessIdentity{BootID: bootID, PIDNamespace: namespace, StartTicks: stat.Starttime},
		SessionID: stat.Session,
	}
}

func liveProcessStat(p procfs.Proc) (procfs.ProcStat, bool) {
	stat, err := p.Stat()
	return stat, err == nil && stat.PID == p.PID && stat.Starttime > 0 && stat.State != "Z" && stat.State != "X"
}

// PreviewSessionUsage sums counters for visible processes in one Linux
// session. RSS can include shared pages. CPU seconds are cumulative.
type PreviewSessionUsage struct {
	PIDs       []int   `json:"pids"`
	RSSBytes   int64   `json:"rss_bytes"`
	CPUSeconds float64 `json:"cpu_seconds"`
}

func inspectPreviewSession(pid int, expected previewProcessIdentity) *PreviewSessionUsage {
	leader := inspectPreviewProcess(pid)
	if leader == nil || leader.Identity != expected || leader.SessionID != pid {
		return nil
	}
	procs, err := procfs.AllProcs()
	if err != nil {
		return nil
	}
	usage := &PreviewSessionUsage{}
	sawLeader := false
	for _, proc := range procs {
		stat, ok := liveProcessStat(proc)
		if !ok || stat.Session != pid || stat.Starttime < expected.StartTicks {
			continue
		}
		sawLeader = sawLeader || (proc.PID == pid && stat.Starttime == expected.StartTicks)
		usage.PIDs = append(usage.PIDs, proc.PID)
		usage.RSSBytes += int64(stat.ResidentMemory())
		usage.CPUSeconds += stat.CPUTime()
	}
	// The original leader must still anchor the session after sampling.
	leader = inspectPreviewProcess(pid)
	if !sawLeader || leader == nil || leader.Identity != expected || leader.SessionID != pid {
		return nil
	}
	sort.Ints(usage.PIDs)
	return usage
}

// PreviewLeaseAudit describes a declared environment and its observed session.
// Checkout retention and disk accounting are owned by the cleaner.
type PreviewLeaseAudit struct {
	ID        string               `json:"lease_id"`
	TaskID    string               `json:"task_id"`
	IssueID   string               `json:"issue_id"`
	Kind      string               `json:"kind"`
	ExpiresAt time.Time            `json:"expires_at"`
	Decision  string               `json:"decision"`
	Session   *PreviewSessionUsage `json:"session,omitempty"`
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
			if session := inspectPreviewSession(rec.PID, *rec.Process); session != nil {
				row.Decision = "would_stop_session"
				row.Session = session
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}
