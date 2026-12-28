### tool-output-spool · Keep large tool output out of the model context and read it back by handle

- **Status:** delivered
- **Verdict:** public
- **PR:** #91
- **Gap:** A large tool result enters the model context whole, with any secret it prints, and is paid for again on every later turn.
- **Reproduce:** At the pin, `server/internal/daemon/execenv/runtime_skill_policy_test.go` fails: task settings carry no hook that bounds tool output.
- **Scope:** In Claude Code task runs, a Bash, Grep, WebFetch, TaskOutput or MCP result above 10,000 characters is redacted, saved in the task's temp directory and replaced by its first and last 1,500 characters and a handle. Of a saved Bash log above 16 MiB, only the start is kept and the notice states the missing size. `multica tool-output read` returns ranges and finds only the current task's handles. Read results and failed tool calls are unchanged. In every runtime, the daemon's MCP proxy bounds tool results above 10,000 characters from the servers it manages the same way, error results included. Each content block that is still shown keeps its place and its fields. The proxy drops output schemas from tool lists, because a large structured copy is cut with the text. It passes event streams through as they arrive, without a bound.
- **Retire when:** Upstream or the runtime bounds and redacts large tool results before model delivery, with a range read.
- **Rollback:** Revert the PR. Spooled files are removed with their task directories.
