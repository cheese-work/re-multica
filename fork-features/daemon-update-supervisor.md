### daemon-update-supervisor · Run a managed daemon under a unit the update helper can trust

- **Status:** delivered
- **Verdict:** public
- **PR:** #213
- **Gap:** Upstream replaces the binary in place and restarts itself. Nothing stops a shell update from writing over an install that is being verified, nothing limits a new image to one start, and nothing checks that a unit stop left no process.
- **Reproduce:** At the pin there is no `multica daemon update-guard`, and `multica update` takes no installation lock. `go test ./internal/daemon/updatetx -run 'Systemd|Exclusive|Preflight'` and `go test ./internal/daemon -run Managed` cover the adapter.
- **Scope:** Library and launch guard only; no command installs a release yet. A systemd user-unit adapter refuses an install unless the unit kills its whole control group, starts the live binary, runs `update-guard` from a pinned copy, and its idle daemon has a recent server answer for every runtime. The guard records the journal beside the live binary; `multica update` then takes the same lock and refuses while an attempt is open. A daemon with `MULTICA_DAEMON_UPDATE_JOURNAL` set runs no auto-update, auto-reload or server-requested update, and never restarts itself; a server-requested restart is reported as unavailable. Its own updater takes the same lock. The preflight waits for claims in flight. A managed install refuses a shell `multica daemon start` or `restart`, and `scripts/install.sh` refuses to replace its binary. A daemon on trial sends its first heartbeat at once. Recovery from a swap that never happened starts the prior daemon without stopping a running one. Nothing activates a managed install yet.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/13438; lacks: an update helper outside the daemon, an installation lock, a launch guard and rollback
- **Retire when:** Upstream installs daemon updates from outside the daemon, under its service manager.
- **Rollback:** Revert the PR, then delete `<binary>.update-journal` and the unit's `ExecStartPre` line on any install that was bootstrapped.
