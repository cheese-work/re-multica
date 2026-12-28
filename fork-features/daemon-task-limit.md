### daemon-task-limit · Change a daemon's task limit from the server, CLI and web app

- **Status:** delivered
- **Verdict:** public
- **PR:** #89
- **Related PRs:** #52. Local live resizing and display of daemon task slots.
- **Gap:** The number of tasks a daemon runs at once can only be changed on the machine that runs it. The server does not know the limit, so nobody can see it or change it remotely, and a runtime cap above it looks effective and is not.
- **Reproduce:** At the pin, `PATCH /api/runtimes/{id}` with `daemon_max_concurrent_tasks` is ignored and runtime responses have no `daemon_slots`; `TestRuntimeDaemonSlots` fails.
- **Scope:** The heartbeat reports the live limit and use; the machine owner, signed in as a person, changes the limit through the API, CLI or web app; the daemon applies and saves it without a restart.
- **Retire when:** Upstream shows a daemon's task limit on the server and lets the machine owner change it live.
- **Rollback:** Revert #89 (web app) and #87 (server and CLI). No schema change; the daemon keeps the last saved limit.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: none (searched: daemon concurrency, daemon task slots); lacks: live local daemon-wide resizing and persistent slot readback.
