### daemon-update-supervisor · Run a managed daemon under a unit the update helper can trust

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Upstream replaces the binary in place and restarts itself. Nothing stops a shell update from writing over an install that is being verified, nothing limits a new image to one start, and nothing checks that a unit stop left no process.
- **Reproduce:** At the pin there is no `multica daemon update-guard`, and `multica update` takes no installation lock. `go test ./internal/daemon/updatetx -run 'Systemd|Exclusive|Preflight'` and `go test ./internal/daemon -run Managed` cover the adapter.
- **Scope:** Library and launch guard only; no command installs a release yet. A systemd user-unit adapter refuses an install unless the unit kills its whole control group, starts the live binary, runs `update-guard` from a pinned copy, and its idle daemon has a recent server answer for every runtime. The guard records the journal beside the live binary; `multica update` then takes the same lock and refuses while an attempt is open. A daemon with `MULTICA_DAEMON_UPDATE_JOURNAL` set runs no auto-update, auto-reload or server-requested update, and does not restart itself while an attempt is open.
- **Retire when:** Upstream installs daemon updates from outside the daemon, under its service manager.
- **Rollback:** Revert the PR, then delete `<binary>.update-journal` and the unit's `ExecStartPre` line on any install that was bootstrapped.
