package execenv

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/pelletier/go-toml/v2"
)

const codexGuardBegin = "# BEGIN multica-managed command guard"
const codexGuardEnd = "# END multica-managed command guard"

var codexGuardBlock = regexp.MustCompile(`(?ms)^` + codexGuardBegin + `.*?^` + codexGuardEnd + `\n*`)

// Install only our own hook and trust in the isolated task config. Append after
// user groups so their source indices and trust identities never change.
func ensureCodexTaskGuard(home string) error {
	root, err := openVerifiedCodexHomeRoot(home, "command guard")
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := root.ReadFile("config.toml")
	if err != nil {
		return err
	}
	base := codexGuardBlock.ReplaceAll(data, nil)
	var cfg struct{ Hooks struct{ PreToolUse []any } }
	if err := toml.Unmarshal(base, &cfg); err != nil {
		return err
	}
	canonical, err := canonicalHookHome(home)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s:pre_tool_use:%d:0", filepath.Join(canonical, "config.toml"), len(cfg.Hooks.PreToolUse))
	// Codex 0.177.4 hashes sorted normalized JSON for this exact declaration:
	// event_name=pre_tool_use, matcher=^Bash$, hooks=[{async:false,
	// command:'"$MULTICA_CLI_PATH" ci-wait-hook',timeout:10,type:command}].
	// Never trust any inherited hook or accept a changed declaration's hash.
	block := fmt.Sprintf(`%s
[[hooks.PreToolUse]]
matcher = "^Bash$"
[[hooks.PreToolUse.hooks]]
type = "command"
command = '"$MULTICA_CLI_PATH" ci-wait-hook'
timeout = 10
[hooks.state.%q]
trusted_hash = "sha256:82d2412c6d69b6e8f35f848e59afd776154442efb1773709fb28bc44f42ca441"
%s
`, codexGuardBegin, key, codexGuardEnd)
	updated := append(bytes.TrimRight(base, "\n"), '\n')
	updated = append(updated, block...)
	var checked map[string]any
	if err := toml.Unmarshal(updated, &checked); err != nil {
		return fmt.Errorf("cannot install Codex command guard: %w", err)
	}
	if bytes.Equal(data, updated) {
		return nil
	}
	return replaceHookFile(root, "config.toml", updated)
}
