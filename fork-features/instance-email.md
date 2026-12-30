### instance-email · Keep self-hosted email on the instance

- **Status:** delivered
- **Verdict:** public
- **PR:** #642
- **Gap:** Account emails and settings name upstream support, and missing mail settings can send from or link to the upstream domain.
- **Reproduce:** Render a recovery-code-used notice on self-host with no support setting. Its help text points to upstream.
- **Retire when:** Upstream supports instance-local senders, links and support, workspace-owner guidance when support is empty, and a direct link to the authenticated recovery-code controls.
- **Rollback:** Revert this change through the normal release process. Unset the optional support address to keep the fix and show workspace-owner guidance.
- **Paths:** `server/internal/publiclinks` reads the instance support address. `apps/web/app/account/security` opens the account's two-step verification controls.
- **Upstream checked:** 76d2270fff8aec6dad25a16de01200a8ca97b278 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/13388; lacks: removal of the upstream fallback and direct security actions in mail.
