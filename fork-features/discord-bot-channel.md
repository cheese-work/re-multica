### discord-bot-channel · Direct messages and mentions to an agent's Discord bot

- **Status:** delivered
- **Verdict:** public
- **PR:** #398
- **Gap:** Upstream main has no Discord adapter. The open upstream implementation needs the fork's explicit binding confirmation and Discord group DM addressing.
- **Reproduce:** Enable Discord in a disposable server, then exercise a direct message, a tagged server message, a tagged group DM, and `/issue`. `TestDiscordInboundGateDB` runs dispatch and delivery against PostgreSQL and a simulated Discord REST server.
- **Scope:** `server/internal/integrations/discord`, `apps/web/app/discord`, `packages/core/discord` and `packages/views/discord`; the shared channel settings and the issue-origin migration.
- **Retire when:** Upstream ships equivalent Discord support with member and invoke checks, an explicit linking step, and a mention requirement in groups.
- **Rollback:** Disable Discord through its server key. Retain the widened origin constraint while Discord-origin issues exist.
- **Upstream checked:** 03bb86c6b44d21cebb2776e892f5b06ede57f16e 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/9319; lacks: a merged Discord implementation.
