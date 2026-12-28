package repocache

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/multica-ai/multica/server/internal/util"
)

// ErrInvalidSparsePath aliases util.ErrInvalidSparsePath so callers inspecting
// repocache errors can distinguish user-input validation failures from git
// runtime failures.
var ErrInvalidSparsePath = util.ErrInvalidSparsePath

// NormalizeSparsePaths validates, canonicalizes, and deduplicates sparse
// checkout directory paths.
func NormalizeSparsePaths(paths []string) ([]string, error) {
	return util.NormalizeSparsePaths(paths)
}

// isSparseCheckoutEnabledContext reports whether core.sparseCheckout is true
// for checkoutPath (checking worktree-scoped config when enabled).
func isSparseCheckoutEnabledContext(ctx context.Context, checkoutPath string) (bool, error) {
	out, err := runGitOutputContext(ctx, "-C", checkoutPath, "config", "--bool", "--get", "core.sparseCheckout")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("read core.sparseCheckout: %w", err)
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// readSparseCheckoutPathsContext returns the active sparse-checkout directory
// paths when sparse checkout is enabled on checkoutPath, or nil when the
// checkout is a full checkout.
func readSparseCheckoutPathsContext(ctx context.Context, checkoutPath string) ([]string, error) {
	enabled, err := isSparseCheckoutEnabledContext(ctx, checkoutPath)
	if err != nil || !enabled {
		return nil, err
	}
	out, err := runGitOutputContext(ctx, "-C", checkoutPath, "sparse-checkout", "list")
	if err != nil {
		return nil, fmt.Errorf("git sparse-checkout list: %w", err)
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		paths = append(paths, line)
	}
	return paths, nil
}

// applySparseCheckoutContext enables cone-mode sparse checkout on checkoutPath
// and configures the materialized directory set. For linked worktrees sharing a
// bare cache, callers must enable extensions.worktreeConfig first so the
// sparse settings stay scoped to this worktree's private config.worktree.
func applySparseCheckoutContext(ctx context.Context, checkoutPath string, sparsePaths []string) error {
	// Set the mode first: `sparse-checkout init` would also turn on
	// worktreeConfig, which the callers have already decided.
	if err := setSparseModeContext(ctx, checkoutPath, "true", "true"); err != nil {
		return err
	}
	args := make([]string, 0, len(sparsePaths)+5)
	args = append(args, "-C", checkoutPath, "sparse-checkout", "set", "--")
	args = append(args, sparsePaths...)
	if out, err := runGitCombinedOutputContext(ctx, args...); err != nil {
		return fmt.Errorf("git sparse-checkout set: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

func setSparseModeContext(ctx context.Context, checkoutPath, enabled, cone string) error {
	for _, kv := range [][2]string{{"core.sparseCheckoutCone", cone}, {"core.sparseCheckout", enabled}} {
		if out, err := runGitCombinedOutputContext(ctx, "-C", checkoutPath, "config", kv[0], kv[1]); err != nil {
			return fmt.Errorf("set %s: %s: %w", kv[0], strings.TrimSpace(string(out)), err)
		}
	}
	return nil
}

// disableSparseCheckoutContext restores a full working tree on a checkout that
// previously had sparse checkout enabled.
func disableSparseCheckoutContext(ctx context.Context, checkoutPath string) error {
	// Not `sparse-checkout disable`: that turns worktreeConfig on halfway and
	// then reads the checkout's config.worktree, which a run can write.
	if err := setSparseModeContext(ctx, checkoutPath, "true", "false"); err != nil {
		return err
	}
	if out, err := runGitCombinedOutputContext(ctx, "-C", checkoutPath, "sparse-checkout", "set", "--", "/*"); err != nil {
		return fmt.Errorf("git sparse-checkout set: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return setSparseModeContext(ctx, checkoutPath, "false", "false")
}
