package repocache

import (
	"bytes"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
)

// InstallCommitReceiptHooks leaves existing user hooks in place. A missing
// receipt keeps review pending if a checkout uses a different hook.
func InstallCommitReceiptHooks(worktreePath string) error {
	repo, err := gitguard.Resolve(worktreePath)
	if err != nil {
		return err
	}
	const marker = "# multica:agent-commit-receipt"
	const hook = `#!/bin/sh
` + marker + `
[ -n "${MULTICA_CLI_PATH:-}" ] && [ -n "${MULTICA_TASK_ID:-}" ] || exit 0
# post-merge supplies a squash flag. post-commit supplies no arguments.
[ "${1:-0}" = 0 ] || exit 0
sha="$(git rev-parse --verify HEAD)" || exit 1
"$MULTICA_CLI_PATH" repo report-commit "$sha"
`
	owns := func(body []byte) bool { return bytes.Contains(body, []byte(marker)) }
	for _, name := range []string{"post-commit", "post-merge"} {
		if err := writeOwnedGitHook(repo.CommonDir, "hooks/"+name, hook, owns); err != nil {
			return err
		}
	}
	return nil
}
