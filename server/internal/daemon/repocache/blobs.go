package repocache

import (
	"context"
	"fmt"
	"strings"
)

// DefaultBranchBlobs refreshes or creates the bare cache and returns the object ID
// of each path on the remote default branch. A path that is not there is
// absent from the result.
func (c *Cache) DefaultBranchBlobs(ctx context.Context, workspaceID, url string, paths []string) (map[string]string, error) {
	// Prompt assembly can run before the task's background sync finishes.
	if err := c.SyncContext(ctx, workspaceID, []RepoInfo{{URL: url}}); err != nil {
		return nil, err
	}
	unlock, err := c.lockRepoURLContext(ctx, workspaceID, url)
	if err != nil {
		return nil, err
	}
	defer unlock()

	barePath := c.Lookup(workspaceID, url)
	if barePath == "" {
		return nil, fmt.Errorf("repository is not cached")
	}
	ref := getRemoteDefaultBranchContext(ctx, barePath)
	if ref == "" {
		return nil, fmt.Errorf("no default branch")
	}
	blobs := make(map[string]string, len(paths))
	for _, p := range paths {
		if out, err := runGitOutputContext(ctx, "-C", barePath, "rev-parse", "--verify", "--quiet", ref+":"+p); err == nil {
			blobs[p] = strings.TrimSpace(string(out))
		}
	}
	return blobs, ctx.Err()
}
