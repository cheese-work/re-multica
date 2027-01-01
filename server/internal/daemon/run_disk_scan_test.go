package daemon

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type vanishedRunEntry struct{ fs.DirEntry }

func (vanishedRunEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }

func TestRunDiskScanSkipsVanishedEntries(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	if err := os.WriteFile(keep, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, duringInfo := range []bool{false, true} {
		walk := func(path string, visit fs.WalkDirFunc) error {
			var err error
			if duringInfo {
				err = visit(filepath.Join(path, "gone"), vanishedRunEntry{entries[0]}, nil)
			} else {
				err = visit(filepath.Join(path, "gone"), nil, fs.ErrNotExist)
			}
			if err != nil {
				return err
			}
			return visit(keep, entries[0], nil)
		}
		got, err := walkDirFootprint(t.Context(), root, time.Time{}, nil, true, walk)
		if err != nil || got.logicalBytes != 4 {
			t.Errorf("duringInfo=%v: measured %d bytes, err=%v", duringInfo, got.logicalBytes, err)
		}
	}
}

func TestRunDiskTruncatedScanStillEnforcesLimit(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_RUN_FOLDER_LIMIT", "on")
	root := t.TempDir()
	runRoot := filepath.Join(root, "run")
	if err := os.Mkdir(runRoot, 0700); err != nil {
		t.Fatal(err)
	}
	const critical = 20 << 30
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &Daemon{
		cfg:            Config{WorkspacesRoot: root, GCDiskCriticalWatermark: critical, GCDiskCriticalWatermarkSet: true},
		logger:         log,
		diskSpaceProbe: func(string) (int64, int64, error) { return critical + runDiskDefault, 512 << 30, nil },
	}
	lease := d.reserveRunDisk(diskModeOn, 1)[0]
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ctx = context.WithValue(ctx, runDiskContextKey{}, runDiskWatch{cancel: cancel, lease: lease, newRoot: runRoot})
	measure := func(context.Context, string, time.Time, []string, bool) (dirFootprint, error) {
		return dirFootprint{physicalBytes: 4096, truncated: true}, nil
	}
	stop := d.watchRunDiskWithMeasure(ctx, runRoot, 4096, log, measure)
	defer stop()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Error("partial scan already at the limit did not cancel")
	}
	stop()
	if runDiskLimitCause(ctx) == nil {
		t.Error("missing folder limit cause")
	}
	if got := len(d.reserveRunDisk(diskModeOn, 1)); got != 0 {
		t.Errorf("truncated scan disabled admission: got %d slots, want 0", got)
	}
}

func TestRunDiskReusedFolderCanStartAtLimit(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_RUN_FOLDER_LIMIT", "on")
	root := t.TempDir()
	runRoot := filepath.Join(root, "run")
	if err := os.Mkdir(runRoot, 0700); err != nil {
		t.Fatal(err)
	}
	const limit = 4096
	d := &Daemon{cfg: Config{WorkspacesRoot: root}}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ctx = context.WithValue(ctx, runDiskContextKey{}, runDiskWatch{cancel: cancel})
	sampled := make(chan struct{})
	measure := func(context.Context, string, time.Time, []string, bool) (dirFootprint, error) {
		close(sampled)
		return dirFootprint{physicalBytes: limit}, nil
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	stop := d.watchRunDiskWithMeasure(ctx, runRoot, limit, log, measure)
	defer stop()
	select {
	case <-sampled:
	case <-time.After(time.Second):
		t.Fatal("reused folder was not measured")
	}
	stop()
	if cause := runDiskLimitCause(ctx); cause != nil {
		t.Fatalf("reused folder could not start for cleanup: %v", cause)
	}
}
