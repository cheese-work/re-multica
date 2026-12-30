### adb-guard · Refuse reserved phones in agent shell commands

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** A shared device server can implicitly select a reserved phone. Agent services can put scripts/adb-guard.py first on PATH as adb with a host-owned policy.
- **Reproduce:** Run the fake client test with the wrapper replaced by the fake binary. The reserved shell command reaches the client.
- **Retire when:** Upstream supplies managed serial restrictions for implicit and explicit selections.
- **Rollback:** Revert the service PATH change and remove the wrapper after draining agent runs.
- **Upstream checked:** 54933bffa71faefa01d14655274a40a8cbb6ca2d 2026-12-30; nearest: none (searched: adb guard); lacks: a reserved-device policy for agent shell commands
