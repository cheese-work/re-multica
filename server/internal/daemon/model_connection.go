package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/modelconnection"
	"github.com/multica-ai/multica/server/pkg/agent"
)

const modelLeaseCapability = modelconnection.Capability
const modelProxyPath = modelconnection.ProxyPath

func supportsManagedClaude(server, version, executable string) bool {
	if !filepath.IsAbs(executable) || (version != "2.1.332" && version != "2.1.346") {
		return false
	}
	var policyDir string
	switch runtime.GOOS {
	case "linux":
		policyDir = "/etc/claude-code"
	case "darwin":
		policyDir = "/Library/Application Support/ClaudeCode"
	default:
		return false
	}
	for _, filename := range []string{"managed-settings.json", "managed-settings.d"} {
		if _, err := os.Lstat(filepath.Join(policyDir, filename)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	address, err := url.Parse(server)
	if err != nil || address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return false
	}
	ip := net.ParseIP(address.Hostname())
	return address.Scheme == "https" || (address.Scheme == "http" && ip.IsLoopback())
}

func (c *Client) modelLease(ctx context.Context, task Task, action, token string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var response struct {
		Token string `json:"token"`
	}
	err := c.postJSON(ctx, "/api/daemon/tasks/"+task.ID+"/model-lease", map[string]string{
		"action": action, "dispatched_at": task.DispatchedAt, "token": token,
	}, &response)
	return response.Token, err
}

func (d *Daemon) openClaudeLease(ctx context.Context, task Task, configDir string) (*agent.ManagedClaudeConnection, func(), error) {
	token, err := d.client.modelLease(ctx, task, "open", "")
	if err != nil || token == "" {
		return nil, nil, errors.New("managed Claude model lease could not be opened")
	}
	closeLease := sync.OnceFunc(func() {
		_, _ = d.client.modelLease(context.WithoutCancel(ctx), task, "close", token)
	})
	connection := &agent.ManagedClaudeConnection{
		ConfigDir: configDir,
		Endpoint:  strings.TrimRight(d.client.BaseURL(), "/") + modelProxyPath,
		Token:     token,
		KeepAlive: func(ctx context.Context, exited <-chan struct{}) {
			defer closeLease()
			timer := time.NewTicker(30 * time.Second)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-exited:
					return
				case <-timer.C:
					// A missed renewal has no effect on the hard TTL. The
					// server tells the next inference request if it expired.
					_, _ = d.client.modelLease(ctx, task, "renew", token)
				}
			}
		},
	}
	return connection, closeLease, nil
}

func (d *Daemon) claudeStoreRoot() string {
	namespace := sha256.Sum256([]byte(d.cfg.Profile))
	return filepath.Join(d.cfg.WorkspacesRoot, ".managed-claude", fmt.Sprintf("%x", namespace))
}

func (d *Daemon) prepareManagedClaude(task Task, taskCtx execenv.TaskContextForEnv, tempDir string) (string, func(), error) {
	conversation := execenv.ConversationKey(d.cfg.Profile, taskCtx)
	if conversation == "" {
		conversation = task.ID
	}
	scope := sha256.Sum256([]byte(strings.Join([]string{
		task.WorkspaceID, task.RuntimeID, task.AgentID, conversation,
	}, "\x00")))
	store := filepath.Join(d.claudeStoreRoot(), fmt.Sprintf("%x", scope))
	// Reuse the daemon's exclusive store deletion reservation as the writer
	// reservation for this conversation. Cleanup can neither race nor wait
	// behind a second writer.
	release, ok := d.reserveStoreForDeletion(store)
	if !ok {
		return "", nil, errors.New("managed Claude conversation is already in use")
	}
	ready := false
	defer func() {
		if !ready {
			release()
		}
	}()
	projects := filepath.Join(store, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		return "", nil, err
	}
	if resolved, err := filepath.EvalSymlinks(projects); err != nil || resolved != projects {
		return "", nil, errors.New("managed Claude transcript store has an unexpected path")
	}
	now := time.Now()
	if err := os.Chtimes(store, now, now); err != nil {
		return "", nil, err
	}
	config, err := os.MkdirTemp(tempDir, "claude-")
	if err != nil {
		return "", nil, err
	}
	if err := os.Symlink(projects, filepath.Join(config, "projects")); err != nil {
		return "", nil, err
	}
	ready = true
	return config, func() {
		now := time.Now()
		_ = os.Chtimes(store, now, now)
		release()
	}, nil
}

// sweepManagedClaudeStores applies the regular Claude idle retention while
// preserving live workdirs and reserving each store against a concurrent run.
func (d *Daemon) sweepManagedClaudeStores(ctx context.Context, dryRun bool) (int, int64) {
	ttl := d.cfg.GCClaudeSessionTTL
	if ttl <= 0 {
		return 0, 0
	}
	root := d.claudeStoreRoot()
	if resolved, err := filepath.EvalSymlinks(root); err != nil || resolved != root {
		return 0, 0
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, 0
	}
	live := collectLiveClaudeEncodedCwds(d.cfg.WorkspacesRoot, d.activeEnvRootsSnapshot())
	cutoff := time.Now().Add(-max(ttl, DefaultGCClaudeSessionGrace))
	count, bytes := 0, int64(0)
	for _, entry := range entries {
		if ctx.Err() != nil || count >= claudeOrphanSweepMaxPerCycle {
			break
		}
		if !entry.IsDir() || len(entry.Name()) != 64 {
			continue
		}
		if _, err := hex.DecodeString(entry.Name()); err != nil {
			continue
		}
		store := filepath.Join(root, entry.Name())
		release, ok := d.reserveStoreForDeletion(store)
		if !ok {
			continue
		}
		size, removed := inspectManagedClaudeStore(ctx, store, cutoff, live, dryRun)
		release()
		if removed {
			count++
			bytes += size
		}
	}
	return count, bytes
}

func inspectManagedClaudeStore(ctx context.Context, store string, cutoff time.Time, live map[string]struct{}, dryRun bool) (int64, bool) {
	info, err := os.Lstat(store)
	if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
		return 0, false
	}
	projects := filepath.Join(store, "projects")
	info, err = os.Lstat(projects)
	if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
		return 0, false
	}
	cwds, err := os.ReadDir(projects)
	if err != nil {
		return 0, false
	}
	for _, cwd := range cwds {
		if _, active := live[cwd.Name()]; active {
			return 0, false
		}
	}
	size, err := dirSizeContext(ctx, store)
	if err != nil || (!dryRun && os.RemoveAll(store) != nil) {
		return 0, false
	}
	return size, true
}

func managedClaudeTranscriptPresent(dir, cwd, session string) bool {
	if _, err := uuid.Parse(session); err != nil || filepath.Base(session) != session || cwd == "" {
		return false
	}
	transcript := filepath.Join(dir, "projects", encodeTranscriptCwd(cwd), session+".jsonl")
	info, err := os.Lstat(transcript)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
