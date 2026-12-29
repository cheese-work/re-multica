### agent-cli-install · Offer to install an agent CLI during Multica setup

- **Status:** delivered
- **Verdict:** public
- **PR:** #477
- **Gap:** A machine without an agent CLI can install Multica but cannot start a local agent runtime.
- **Reproduce:** On a machine without an agent CLI on PATH, paste the Add a machine installer command into a terminal. The upstream installer provides no agent CLI install step.
- **Retire when:** Upstream offers to install an agent CLI while preserving the shell installer's bin-directory output and unattended operation.
- **Rollback:** Revert the PR. Remove an installed agent CLI through its vendor's uninstall instructions if desired.
- **Upstream checked:** e1845ed528e6be6b9b3efdb54d1d3096c851ef2e 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/13840; lacks: an install prompt and an agent CLI installation path
