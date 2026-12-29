package daemon

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// toolOutputStoreName is the directory of saved tool outputs, under the
	// workspaces root. The walks over that root skip dot directories.
	toolOutputStoreName = ".tool-output"
	toolOutputMaxAge    = 7 * 24 * time.Hour
	toolOutputMaxBytes  = 1 << 30
	toolOutputPointer   = ".session"
)

// toolOutputSession is where one run saves large tool outputs. Each agent
// session has a directory with a random name, and a pointer file named by a
// hash of the workspace, agent, provider and session leads to it. A run learns
// only its own directory, so it cannot read what another agent or another
// session saved.
type toolOutputSession struct {
	store, scope, dir, prior string
	before                   map[string]bool // saved by earlier runs
}

func openToolOutputSession(workspacesRoot, provider string, task Task) (*toolOutputSession, error) {
	s := &toolOutputSession{
		store: filepath.Join(workspacesRoot, toolOutputStoreName),
		scope: strings.Join([]string{task.WorkspaceID, task.AgentID, provider}, "\x00"),
	}
	if err := os.MkdirAll(s.store, 0o700); err != nil {
		return nil, err
	}
	if task.PriorSessionID != "" {
		if dir := s.lookup(task.PriorSessionID); dir != "" {
			s.dir, s.prior, s.before = dir, task.PriorSessionID, map[string]bool{}
			entries, _ := os.ReadDir(dir)
			for _, entry := range entries {
				s.before[entry.Name()] = true
			}
			return s, nil
		}
	}
	return s, s.startFresh()
}

// startFresh gives the run an empty directory that no session has yet.
func (s *toolOutputSession) startFresh() (err error) {
	s.prior, s.before = "", nil
	s.dir, err = os.MkdirTemp(s.store, "")
	return err
}

func (s *toolOutputSession) pointer(session string) string {
	sum := sha256.Sum256([]byte(s.scope + "\x00" + session))
	return filepath.Join(s.store, hex.EncodeToString(sum[:])+toolOutputPointer)
}

func (s *toolOutputSession) lookup(session string) string {
	name, err := os.ReadFile(s.pointer(session))
	if err != nil || len(name) == 0 || filepath.Base(string(name)) != string(name) || name[0] == '.' {
		return ""
	}
	dir := filepath.Join(s.store, string(name))
	if info, err := os.Lstat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

// settle ties what the run saved to the session it ended on, for the next run
// that resumes it. A daemon that dies mid-run does not get here: a first run's
// outputs are then lost to the session, and the agent has to rerun the tool.
func (s *toolOutputSession) settle(session string) error {
	switch {
	case session == "" && s.prior == "":
		return os.RemoveAll(s.dir) // nothing can resume into it
	case session == "":
		return nil
	case s.prior != "" && s.prior != session:
		if err := s.splitFromPrior(); err != nil {
			return err
		}
	}
	if dir := s.lookup(session); dir != "" && dir != s.dir {
		return nil // the session has its own directory
	}
	// Keep the mount path stable through empty turns and renew its age for GC.
	now := time.Now()
	if err := os.Chtimes(s.dir, now, now); err != nil {
		return err
	}
	return os.WriteFile(s.pointer(session), []byte(filepath.Base(s.dir)), 0o600)
}

// splitFromPrior moves this run's outputs out of the directory of the session
// it was to resume, because the runtime started another one.
func (s *toolOutputSession) splitFromPrior() error {
	from, before := s.dir, s.before
	entries, err := os.ReadDir(from)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := s.startFresh(); err != nil {
		return err
	}
	for _, entry := range entries {
		if !before[entry.Name()] {
			err = errors.Join(err, os.Rename(filepath.Join(from, entry.Name()), filepath.Join(s.dir, entry.Name())))
		}
	}
	return err
}

// pruneToolOutputs deletes outputs past their age, then the oldest ones until
// the rest fits maxBytes, then what is left of sessions without outputs.
func pruneToolOutputs(workspacesRoot string, maxBytes int64, now time.Time) (files int, bytes int64) {
	type output struct {
		path string
		info fs.FileInfo
	}
	store := filepath.Join(workspacesRoot, toolOutputStoreName)
	expired := func(info fs.FileInfo) bool { return now.Sub(info.ModTime()) > toolOutputMaxAge }
	var outputs []output
	var total int64
	entries, _ := os.ReadDir(store)
	for _, entry := range entries {
		saved, _ := os.ReadDir(filepath.Join(store, entry.Name()))
		for _, file := range saved {
			if info, err := file.Info(); err == nil && info.Mode().IsRegular() {
				outputs = append(outputs, output{filepath.Join(store, entry.Name(), file.Name()), info})
				total += info.Size()
			}
		}
	}
	slices.SortFunc(outputs, func(a, b output) int { return cmp.Compare(a.info.ModTime().UnixNano(), b.info.ModTime().UnixNano()) })
	for _, o := range outputs {
		if !expired(o.info) && total <= maxBytes {
			break
		}
		if os.Remove(o.path) == nil {
			files++
			bytes += o.info.Size()
			total -= o.info.Size()
		}
	}
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && expired(info) {
			_ = os.Remove(filepath.Join(store, entry.Name())) // a directory goes only when empty
		}
	}
	return files, bytes
}
