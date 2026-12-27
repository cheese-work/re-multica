### runtime-machine-cli · Pause, resume and drain a machine from the CLI

- **Status:** delivered
- **Verdict:** public
- **PR:** #267
- **Gap:** A machine can be paused, resumed and drained in the web app only. `multica daemon drain` hands over to a new daemon on the same machine, so it does not empty the machine.
- **Reproduce:** Run `multica runtime drain <runtime-id>`. At the pin the command does not exist. `cmd_runtime_machine_test.go` fails without `cmd_runtime_machine.go`.
- **Retire when:** Upstream has CLI commands that pause, resume and drain a whole machine.
- **Rollback:** Revert the PR. It adds no endpoint, no migration and no stored data.
- **Upstream checked:** 355c669d79eed556a3ae1af29b139471ee5e5c74 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/4123; lacks: a CLI command, and moving the runs of a machine to other machines
