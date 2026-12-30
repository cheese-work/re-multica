### daemon-control-access · Authorize daemon controls and guard sandboxed environments

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Machine controls and sandboxed runs need distinct access policies at the daemon API.
- **Reproduce:** Run `TestDaemonRouteAccess` and `TestSandboxHostRejectsEnvironmentStart` against the daemon.
- **Scope:** `server/internal/daemon/controlauth/`, access rules for the daemon health listener, the CLI and updater control clients, and host-command policy for environments and CLI app activation.
- **Retire when:** Upstream authenticates daemon controls separately from task operations and confines repository commands started for sandboxed runs.
- **Rollback:** Revert the PR and roll back the helper and daemon together.
- **Upstream checked:** 54933bffa71faefa01d14655274a40a8cbb6ca2d 2026-12-30; nearest: none (searched: daemon control authentication, sandboxed environments, health routes); lacks: separate local control authentication and sandbox checks for declared environment commands.
