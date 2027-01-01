package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// runDiskScan carries a sweep across polling intervals. ReadDir(1) uses the
// directory's buffered iterator, so even one very wide directory can resume.
type runDiskScan struct {
	maxEntries int
	root       *os.Root
	identity   os.FileInfo
	current    *os.File
	currentDir string
	pending    []string
	linked     map[inodeKey]struct{}
	bytes      int64
}

func (s *runDiskScan) close() {
	if s.current != nil {
		_ = s.current.Close()
	}
	if s.root != nil {
		_ = s.root.Close()
	}
	*s = runDiskScan{maxEntries: s.maxEntries}
}

func (s *runDiskScan) next(ctx context.Context, path string, deadline time.Time) (_ dirFootprint, err error) {
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return dirFootprint{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return dirFootprint{}, err
	}
	if !info.IsDir() || info.Mode()&linkedDirModes != 0 {
		return dirFootprint{}, fmt.Errorf("run root is not a directory")
	}
	if s.root != nil && !os.SameFile(info, s.identity) {
		s.close()
	}
	if s.root == nil {
		s.root, err = os.OpenRoot(path)
		if err != nil {
			return dirFootprint{}, err
		}
		opened, err := s.root.Stat(".")
		if err != nil {
			return dirFootprint{}, err
		}
		if !os.SameFile(info, opened) {
			return dirFootprint{}, fmt.Errorf("run root changed while opening it")
		}
		s.identity = info
		s.pending = []string{"."}
		s.linked = make(map[inodeKey]struct{})
	}
	for i := 0; i < s.maxEntries && time.Now().Before(deadline); i++ {
		if err := ctx.Err(); err != nil {
			return dirFootprint{}, err
		}
		if s.current == nil {
			if len(s.pending) == 0 {
				result := dirFootprint{physicalBytes: s.bytes}
				s.close()
				return result, nil
			}
			s.currentDir = s.pending[0]
			s.pending[0] = ""
			s.pending = s.pending[1:]
			if err := s.openDirectory(); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return dirFootprint{}, err
			}
			continue
		}
		entries, err := s.current.ReadDir(1)
		if errors.Is(err, io.EOF) || errors.Is(err, fs.ErrNotExist) {
			_ = s.current.Close()
			s.current = nil
			continue
		}
		if err != nil {
			return dirFootprint{}, err
		}
		// A buffered entry can vanish during ReadDir's metadata lookup.
		if len(entries) == 0 {
			continue
		}
		entry := entries[0]
		name := filepath.Join(s.currentDir, entry.Name())
		if entry.Type()&linkedDirModes != 0 {
			continue
		}
		if entry.IsDir() {
			s.pending = append(s.pending, name)
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return dirFootprint{}, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		meta := readFilePhysicalMeta(info, filepath.Join(path, name))
		if meta.valid && meta.ino != 0 && meta.nlink > 1 {
			key := inodeKey{dev: meta.dev, ino: meta.ino}
			if _, seen := s.linked[key]; seen {
				continue
			}
			s.linked[key] = struct{}{}
		}
		s.bytes += meta.allocatedBytes
	}
	return dirFootprint{physicalBytes: s.bytes, truncated: true}, nil
}

func (s *runDiskScan) openDirectory() error {
	info, err := s.root.Lstat(s.currentDir)
	if err != nil || !info.IsDir() || info.Mode()&linkedDirModes != 0 {
		return err
	}
	dir, err := s.root.Open(s.currentDir)
	if err != nil {
		return err
	}
	opened, err := dir.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = dir.Close()
		return err
	}
	s.current = dir
	return nil
}
