---
name: verify-re-multica
description: Launch the local web app, drive a changed feature, and collect reproducible browser proof before review.
---

# Verify re-multica

## Launch
Work from the repository root. Use synthetic data and an isolated development database;
the E2E login fixture writes verification rows. Never point it at a shared or production database.
Read `CONTRIBUTING.md` for prerequisites (Node 22+, pnpm, Go, PostgreSQL).
Before starting the disposable backend, set `RATE_LIMIT_AUTH=1000` and
`RATE_LIMIT_AUTH_VERIFY=1000` in its checkout env file, matching CI's E2E setup.
The map suite creates many logins; default limits produce `send-code failed: 429`.
Never raise these limits on a shared server; do not retry a throttled suite blindly.
Record `git rev-parse HEAD` and `git status --short` before testing.
Inside a Multica run, list environments with `"$MULTICA_CLI_PATH" env list --output json`,
then start `"$MULTICA_CLI_PATH" env start web` from this checkout if none belongs to it.
Outside Multica, use `make up C=api,collab,web`. Note what you started for cleanup.
Missing tools or a failed start is a blocker: preserve the first error; never use the live app instead.

## Doctor
Inside Multica, use `"$MULTICA_CLI_PATH" env list --output json` to check this checkout's
environment state; `make status` can fail there even while the environment is running.
Outside Multica, use `make status`. In either case, verify the actual endpoints below.
App URL variables may be unset in the run shell. Load this checkout's `.env.worktree`
(or `.env`) in a separate test shell, without printing secrets; keep the original
runtime shell for Multica commands so app settings do not replace its credentials:

```bash
set -e
env_file=.env.worktree
[ -f "$env_file" ] || env_file=.env
set -a
. "./$env_file"
set +a
export PLAYWRIGHT_BASE_URL="${FRONTEND_ORIGIN:?Missing checkout frontend origin}"
: "${NEXT_PUBLIC_API_URL:?Missing checkout API URL}"
curl -fsS "$PLAYWRIGHT_BASE_URL/login" -o /dev/null
curl -fsS "$NEXT_PUBLIC_API_URL/health"
curl -fsS "$NEXT_PUBLIC_API_URL/readyz"
pnpm exec playwright install chromium
```

`/health` identifies the API process/build; `/readyz` must report the database and
required migrations healthy. Use the real frontend origin; the daemon URL is a redirect.
The daemon's ready signal alone is insufficient (it accepts redirects and 404s).
Always run the Chromium install above before Drive; `playwright --version` succeeds
even when the browser is absent. An already installed browser is reused.
Keep API, frontend and database from the same checkout; do not silently switch builds.

## Drive
Read [feature-map.md](feature-map.md): routes/spec references are generated, entry paths and selectors are curated.
Run `node scripts/check-verification-map.mjs`; after a route/spec change, update
`features.json`, run the checker with `--write`, and inspect the diff.
Start with `pnpm exec playwright test --config=.claude/skills/verify-re-multica/playwright.config.ts`.
This opens Issues, Agents and Settings at 1440px and 390px, saving six screenshots,
and checks the map's exact selectors on every screen without an extra seed at both widths.
Selectors use `page.locator(selector)`, not executable JavaScript. The map records the
English locale, default server configuration and seed fixtures. Apps checks its
unavailable state with Composio disabled; this does not prove the configured directory.
The four rows needing seeds are skipped by this guard; run their linked specs separately.
Run only the map guard with the same config plus `feature-map.spec.ts`.
Set `VERIFY_CHROME=1` to use an installed Chrome instead of Playwright Chromium.
For the changed behavior, reuse `e2e/helpers.ts` and `e2e/fixtures.ts` in a focused spec;
run `pnpm exec playwright test e2e/<spec>.spec.ts --trace on --screenshot on`.
Check the spec's viewport: many explicitly override it, so a CLI default does not prove mobile.
Exercise an action, failure and retry where applicable, then reload to check persistence.
Use real clicks without `force`: visible controls can still be covered by transparent overlays.
For a past CHANGES replay, use the review's exact failing scenario on its original revision
and the fixed revision; report both SHAs and observed assertions, not a hypothetical claim.

## Evidence
Keep screenshots and traces in ignored `test-results/`. The smoke suite fails on page errors,
console errors and failed API responses; diagnose any failure before claiming PASS.
Record command, source SHA, dirty diff, frontend/API origin, viewport, action and visible result.
Three loaded pages are smoke coverage; run the feature's regression spec before review.
Inspect every screenshot and trace for synthetic-only data and secrets before sharing;
traces may contain authentication headers. Attach sanitized proof to the issue/PR using its upload tool.
Report PASS, PARTIAL or NOT-RUN per check. A missing browser or unhealthy API is never PASS.

## Cleanup
The smoke suite calls `api.cleanup()` and `api.deleteWorkspace()` even after failure.
In this repository, `env stop web` can run `make destroy` when the last owned component
stops: it can drop the environment database and remove its CLI profile. Use it only
for the disposable checkout database established in Launch, after preserving evidence.
Stop only the environment you started: `"$MULTICA_CLI_PATH" env stop web`, or `make down`
outside Multica. Do not stop a borrowed environment or delete a shared database.
Inside Multica, list environments again and confirm this checkout has no running instance;
record the stop output, including whether the database was destroyed or retained.
Outside Multica, use `make status`; after destruction, "No environment registered" is expected.
Record a stopped/borrowed receipt; a borrowed environment should remain running.
Keep evidence until attached; leave no browser or test-owned service running.
