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
	return installCommitReceiptHooks(repo.CommonDir)
}

func installCommitReceiptHooks(gitDir string) error {
	const marker = "# multica:agent-commit-receipt"
	const hook = `#!/bin/sh
` + marker + `
[ -n "${MULTICA_CLI_PATH:-}" ] && [ -n "${MULTICA_TASK_ID:-}" ] || exit 0
sha="$(git rev-parse --verify HEAD)" || exit 1
marker="$(git rev-parse --git-path multica-squash-sources)" || exit 1
`
	hooks := map[string]string{
		"post-commit": `
for state in rebase-merge rebase-apply; do
  [ ! -d "$(git rev-parse --git-path "$state")" ] || exit 0
done
"$MULTICA_CLI_PATH" repo report-commit "$sha" && rm -f -- "$marker"
`,
		"post-merge": `
if [ "$1" = 1 ]; then
  message="$(git rev-parse --git-path SQUASH_MSG)" || exit 1
  { printf '%s\n' "$sha"; awk '/^commit [0-9a-f]+$/ && length($2) == 40 { print $2 }' "$message"; } > "$marker"
else
  "$MULTICA_CLI_PATH" repo report-commit "$sha"
fi
`,
		"post-rewrite": `
[ "$1" = rebase ] || exit 0
# Group all original commits mapped to one result before reporting it.
awk '$1 != $2 && $1 ~ /^[0-9a-f]+$/ && $2 ~ /^[0-9a-f]+$/ {
  sources[$2] = sources[$2] " " $1
} END { for (sha in sources) print sha sources[sha] }' |
while read -r sha sources; do
  # Fields are validated hex by awk and checked again by the daemon.
  "$MULTICA_CLI_PATH" repo report-commit "$sha" $sources || exit 1
done
`,
	}
	owns := func(body []byte) bool { return bytes.Contains(body, []byte(marker)) }
	for name, body := range hooks {
		if err := writeOwnedGitHook(gitDir, "hooks/"+name, hook+body, owns); err != nil {
			return err
		}
	}
	return nil
}
