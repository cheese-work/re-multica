package daemon

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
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
	measure := func(context.Context, string, time.Time) (dirFootprint, error) {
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

func TestRunDiskReusedFolderCanStartWithTruncatedBaseline(t *testing.T) {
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
	measure := func(context.Context, string, time.Time) (dirFootprint, error) {
		close(sampled)
		return dirFootprint{physicalBytes: limit, truncated: true}, nil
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

func TestRunDiskScanProgressAcrossPasses(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"one", "two", "three"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := measureDirFootprint(root, time.Now().Add(time.Second), nil).physicalBytes
	scan := runDiskScan{maxEntries: 1}
	defer scan.close()
	first, err := scan.next(t.Context(), root, time.Now().Add(time.Second))
	if err != nil || !first.truncated || first.physicalBytes >= want {
		t.Fatalf("first bounded pass = %+v, %v; full size = %d", first, err, want)
	}
	for range 5 {
		got, err := scan.next(t.Context(), root, time.Now().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if !got.truncated {
			if got.physicalBytes != want {
				t.Fatalf("complete sweep measured %d bytes, want %d", got.physicalBytes, want)
			}
			return
		}
	}
	t.Fatal("bounded passes never completed the sweep")
}

func TestRunDiskIncludesLowerBoundsInP90(t *testing.T) {
	for _, tc := range []struct {
		name      string
		truncated bool
		limit     int64
	}{
		{name: "truncated", truncated: true, limit: runDiskLimit},
		{name: "limit-hit", limit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_DAEMON_RUN_FOLDER_LIMIT", "log")
			root := t.TempDir()
			runRoot := filepath.Join(root, "run")
			if err := os.Mkdir(runRoot, 0700); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			d := &Daemon{cfg: Config{WorkspacesRoot: root}, logger: log}
			d.runDisk.history = make([]runDiskSample, 7)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			ctx = context.WithValue(ctx, runDiskContextKey{}, runDiskWatch{cancel: cancel, lease: &runDiskReservation{expected: runDiskDefault}, newRoot: runRoot})
			const observed = 2 << 30
			measure := func(context.Context, string, time.Time) (dirFootprint, error) {
				return dirFootprint{physicalBytes: observed, truncated: tc.truncated}, nil
			}
			d.watchRunDiskWithMeasure(ctx, runRoot, tc.limit, log, measure)()
			if got := d.reserveRunDisk(diskModeLog, 1)[0].expected; got != observed {
				t.Errorf("expected reservation = %d, want %d", got, observed)
			}
			if output := logs.String(); !strings.Contains(output, "lower_bound=true") || !strings.Contains(output, "peak_growth_bytes=2147483648") {
				t.Errorf("missing calibration evidence: %s", output)
			}
		})
	}
}

func TestRunDiskScanResumesAfterBufferedFilesVanish(t *testing.T) {
	root := t.TempDir()
	var paths []string
	for _, name := range []string{"one", "two", "three", "four"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	scan := runDiskScan{maxEntries: 1}
	defer scan.close()
	pass := func() dirFootprint {
		t.Helper()
		got, err := scan.next(t.Context(), root, time.Now().Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	pass()          // Open the directory.
	first := pass() // Read one entry and buffer the rest on Linux.
	if !first.truncated || first.physicalBytes <= 0 {
		t.Fatalf("expected a partial measurement, got %+v", first)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for range len(paths) + 3 {
		if got := pass(); !got.truncated {
			return
		}
	}
	t.Fatal("sweep did not complete after the buffered entries vanished")
}

func TestRunDiskUnknownBaselineKeepsDefaultEstimate(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_RUN_FOLDER_LIMIT", "log")
	root := t.TempDir()
	runRoot := filepath.Join(root, "run")
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	d := &Daemon{cfg: Config{WorkspacesRoot: root}, logger: log}
	measure := func(context.Context, string, time.Time) (dirFootprint, error) {
		return dirFootprint{physicalBytes: runDiskLimit, truncated: true}, nil
	}
	for range 8 {
		lease := &runDiskReservation{expected: runDiskDefault}
		ctx, cancel := context.WithCancelCause(t.Context())
		ctx = context.WithValue(ctx, runDiskContextKey{}, runDiskWatch{cancel: cancel, lease: lease})
		d.watchRunDiskWithMeasure(ctx, runRoot, runDiskLimit, log, measure)()
		cancel(nil)
	}
	if got := d.reserveRunDisk(diskModeLog, 1)[0].expected; got != runDiskDefault {
		t.Errorf("reservation from unknown baselines = %d, want %d", got, runDiskDefault)
	}
	if output := logs.String(); !strings.Contains(output, "baseline_known=false") || !strings.Contains(output, "peak_allocated_bytes=5368709120") {
		t.Errorf("missing calibration evidence: %s", output)
	}
}
