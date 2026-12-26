### tailscale-environments · Open a remote daemon environment over Tailscale

- **Status:** delivered
- **Verdict:** public
- **PR:** #41
- **Gap:** The link for an environment run by a remote daemon points at `localhost`, so it opens the machine of the viewer, not the daemon.
- **Reproduce:** At the pin, `server/internal/daemon/localenv/public.go` does not exist and `public_test.go` fails to build.
- **Scope:** `server/internal/daemon/localenv/public.go` and the opt-in `MULTICA_ENV_PUBLIC_HOST` and `MULTICA_ENV_TAILSCALE` daemon settings.
- **Retire when:** Upstream lets another machine open an environment of a remote daemon over a private network.
- **Rollback:** Unset both settings, or revert the PR. No schema change.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/10985; lacks: a tailnet bridge for servers that listen on loopback only
