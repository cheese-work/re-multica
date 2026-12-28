package repocache

import (
	"context"
	"fmt"
	"strings"
)

// DefaultBranchBlobs fetches the cached bare clone and returns the object id
// of each path on the remote default branch. A path that is not there is
// absent from the result.
func (c *Cache) DefaultBranchBlobs(ctx context.Context, workspaceID, url string, paths []string) (map[string]string, error) {
	barePath := c.Lookup(workspaceID, url)
	if barePath == "" {
		return nil, fmt.Errorf("repository is not cached")
	}
	blobs := make(map[string]string, len(paths))
	err := c.WithRepoLockContext(ctx, barePath, func() error {
		if err := gitFetchContext(ctx, barePath); err != nil {
			return err
		}
		ref := getRemoteDefaultBranchContext(ctx, barePath)
		if ref == "" {
			return fmt.Errorf("no default branch")
		}
		for _, p := range paths {
			if out, err := runGitOutputContext(ctx, "-C", barePath, "rev-parse", "--verify", "--quiet", ref+":"+p); err == nil {
				blobs[p] = strings.TrimSpace(string(out))
			}
		}
		return nil
	})
	return blobs, err
}
