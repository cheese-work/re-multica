# Fork features

This file records every change this fork carries on top of upstream
[multica-ai/multica](https://github.com/multica-ai/multica). Each row explains
why upstream falls short, how to reproduce the gap, when the patch can be removed
and how to undo it. The file describes the fork. It does not authorize work,
merging or deployment.

`node scripts/check-fork-features.mjs` validates this file and runs in
`pnpm test:scripts`.

## Rules

- **One entry per fork change**, added in the PR that makes the change as its
  own file in [`fork-features/`](fork-features/README.md). Add no table rows and
  edit no totals, so that two PRs never edit the same lines. The counts under
  Architecture C check are a frozen snapshot: the check script prints the
  current feature-row share.
- **Status:** `planned` means approved with no merged PR, so the PR cell is `—`.
  `delivered` means merged to `main`, with the PR number. `retired` means
  upstream shipped the behavior and the patch was removed, with the removing PR.
  A planned row claims nothing about the code.
- **Verdict** (Architecture C): `public` (generic code in this fork),
  `private-config` (workspace data or configuration, never in this repository),
  `plugin-<name>` (a native plugin) or `drop`. Only `public` counts toward the
  public share.
- **Generic only.** No organization, person, agent, host or tracker names in
  rows. Rule values such as title tokens, issue-key patterns and line budgets
  come from workspace configuration. Private context stays on the tracking issue.
- **Stay close to upstream.** Put fork code in its own files, reuse upstream
  components and patterns, and keep edits to upstream files to a line or two.
  `scripts/check-upstream-conflicts.mjs` fails a PR that adds merge conflicts
  with upstream `main`.
- **Retire on proof.** When upstream ships an equivalent, replay the row's
  reproduction without the patch. If it passes, remove the code and mark the
  row `retired`.

## Baseline

- Fork `main` pin: `ab7c17f1781ad91faddabe39c5b945dfaa29179a`. It is an ancestor of
  upstream `main`, so the fork had no delta before this file.
- Upstream `main` checked on 2026-12-19: `7665d8f7f348baca3495e14f6d40e10b46651f52`,
  99 commits ahead of the pin. Every gap below was re-checked at both commits.

## Ledger

| ID | Change | Status | Verdict | PR |
| --- | --- | --- | --- | --- |
| S0 | Fork ledger and its consistency check | delivered | public | #2 |
| S1 | Reconcile PR lifecycle from the existing REST snapshot | delivered | public | #3 |
| S4a-1 | GitHub App check-run writer with a PR title rule | planned | public | — |
| S4a-2 | Merge-base production-line budget check | planned | public | — |
| S4b | Workspace-scoped review verification and an `agent-review` status for the current PR head | planned | public | — |
| S5a | Refuse a done-category status while a closing PR is open | planned | public | — |
| S6 | Highlight mentions of the current user and `@all` | planned | public | — |
| S7 | Mirror linked PR reviews and comments as the linked member | planned | public | — |
| S8 | Preview same-runtime compute and optional server selections | delivered | public | #13 |
| S9 | Data-growth guard for issue reads, board and thread rendering | planned | public | — |
| S10 | Pass granted Workflows write on to managed agent repository tokens | retired | public | #101 |
| S11 | MCP `get_issue` returns each file once and the latest comments | planned | public | — |
| S12 | Canonical viewer time zone names for date-bucketed usage queries | planned | public | — |
| S13 | Runtime pool per agent: data model and capability-aware selection | planned | public | — |
| S14 | Server-hosted pinned daemon release mirror with SHA-256 checks | planned | public | — |
| S15 | Read-only Eco, Balanced and Deep comparison for one agent | planned | public | — |
| S16 | Task-bound agent configuration proposals that change no settings | planned | public | — |
| S17 | Select one eligible preset for one task and refuse unsafe launch settings | planned | public | — |
| S18 | Reserve one approved run preset for one queued issue task | planned | public | — |
| S19 | Fork changelog on `/changelog` and build version readback | planned | public | — |
| S20 | Gated qualification build of server, web and CLI from one commit | planned | public | — |
| S21 | Stage only signed, approved daemon releases without installing them | planned | public | — |
| S22 | Freeze a reserved run preset at claim and refuse lapsed or unsupported claims | planned | public | — |
| S23 | Run a workflow step on the run preset tier it names | planned | public | — |
| S24 | Owner-gated deployment of a qualified commit by digest, with readback and rollback | planned | public | — |
| S25 | Requeue transient provider rejections after a bounded, persisted cooldown | planned | public | — |
| S26 | Drain a daemon without interrupting running tasks, so a successor claims at once | planned | public | — |
| S27 | Block an in-progress issue when its transient retries run out | planned | public | — |
| S28 | Cap the handoff note an issue write can queue at 4,000 bytes | planned | public | — |
| S30 | Workspace run admission gate: pause, unchanged, answered head, run cap and WIP cap | planned | public | — |
| S31 | Set up a working workspace from an existing one with one command | planned | public | — |
| S32 | Give a detected server a link only when its port answers HTTP or HTTPS | planned | public | — |
| S33 | Stop Eco from trusted outcomes and refuse stopped Eco at claim | planned | public | — |

### S0 · Fork ledger and its consistency check

- **Gap:** Upstream is not a fork, so it has no record of fork deltas or retirement tests.
- **Reproduce:** At the pin, `test -f FORK-FEATURES.md` fails and no script checks a ledger.
- **Retire when:** Never while any row is `planned` or `delivered`. Remove it only when the fork has no delta.
- **Rollback:** Revert the PR. It changes no runtime path, so the app is unaffected. `pnpm test:scripts` passes without the file.

### S1 · Reconcile PR lifecycle from the existing REST snapshot

- **Gap:** The snapshot refresh already fetches `GET /repos/{owner}/{repo}/pulls/{number}`, but `restPullRequest` in `server/internal/integrations/ghsnapshot/snapshot.go` decodes only the head SHA and mergeability. Only the `pull_request` webhook updates `state`, `draft` and `merged_at`. If that webhook is missed, the stored PR stays stale, and wakeups waiting for `merged` never fire.
- **Reproduce:** Store a linked PR as open. Serve a REST payload with `state: closed` and `merged: true`. Run one snapshot refresh. The stored state is still open.
- **Retire when:** The same fixture reconciles to merged on upstream without the patch.
- **Rollback:** Revert the PR. Remove only the query changes, with no schema migration. Then check that a `pull_request` webhook still updates state.

### S4a-1 · GitHub App check-run writer with a PR title rule

- **Gap:** The server only reads check runs, and has no check-run write. The webhook handler ignores every event except installation, `pull_request` and CI refresh triggers. Native plugins receive issue events and schedules, but no PR events. So the only way to enforce a title rule is a workflow file in every repository.
- **Reproduce:** On a connected repository, open a PR whose title breaks the workspace rule. No check run appears.
- **Retire when:** Upstream posts check runs, or a native plugin can receive PR webhooks and post a check.
- **Rollback:** First remove the check from any ruleset that requires it, so open PRs are not blocked. Then revert. The App's `checks:write` permission is an owner decision that is recorded on the tracking issue.

### S4a-2 · Merge-base production-line budget check

- **Gap:** No upstream check measures production lines against the PR merge base, with stacked PRs measured against their parent branch.
- **Reproduce:** Open a PR whose production lines exceed the configured budget, then force-push a rebase. Neither push gets a signal.
- **Retire when:** Upstream ships an equivalent check, or the plugin route from S4a-1 can carry it.
- **Rollback:** First turn the rule off in workspace configuration, then revert. S4a-1 keeps working.

### S4b · Workspace-scoped review verification and an `agent-review` status for the current PR head

- **Gap:** No API proves that an independent review exists for a PR's current head. CI therefore cannot verify a reviewer without trusted access to the workspace, and no single status can gate native auto-merge on review provenance and change risk. The server has no merge-tier classifier and no rule that binds a PASS to one head, base and label set.
- **Reproduce:** Ask the server to verify the review for a PR head. No endpoint exists, so the request returns 404. At the pin, `server/internal/agentreview` does not exist and its tests fail to build: a PASS must turn pending after a base retarget or label change at the same head, a `tier-2` label or Tier 2 path must fail, and a reviewer from an author's model lab or an unknown lab must fail.
- **Retire when:** Upstream ships a review-provenance API or check, and the `agentreview` fixtures pass against it without this code.
- **Rollback:** First remove `agent-review` from any ruleset that requires it, so open PRs are not blocked. Then revert. The endpoint returns 404 again and the status stops posting. The decision package alone has no caller and reverts cleanly.

### S5a · Refuse a done-category status while a closing PR is open

- **Gap:** An issue can move to a done-category status while a linked PR with closing intent is still open. Plugins cannot refuse an issue update synchronously.
- **Reproduce:** Link an open PR with `close_intent=true` to an issue. Set the issue to a done-category status. The request succeeds.
- **Retire when:** Upstream refuses the same transition.
- **Rollback:** Revert. Waiver records already written to the issue activity log stay readable. The user-facing surface needs an approved design before implementation.

### S6 · Highlight mentions of the current user and `@all`

- **Gap:** Every member mention renders with the same `mention` style, so a reader cannot pick out their own mentions.
- **Reproduce:** Render one comment that mentions the signed-in user, `@all` and another member, on web and on mobile. All three chips look the same on both.
- **Retire when:** On upstream without the patch, the signed-in user's mention and `@all` both render distinctly from other members' mentions, on web and on mobile.
- **Rollback:** Revert. The change touches styles and tokens only. It needs an approved design before implementation.

### S7 · Mirror linked PR reviews and comments as the linked member

- **Gap:** GitHub `pull_request_review`, `pull_request_review_comment` and `issue_comment` webhooks are acknowledged and then dropped. Reviews on a linked PR never reach the issue. Upstream already stores each user's GitHub identity.
- **Reproduce:** Approve a linked PR on GitHub. The issue timeline does not change.
- **Retire when:** Upstream mirrors PR reviews and comments onto linked issues.
- **Rollback:** Revert. Comments that were already mirrored stay as normal comments. It needs an approved design before implementation.

### S8 · Preview same-runtime compute and optional server selections

- **Gap:** The base reads the current agent at claim. It has no per-run preview of a selected compute tier and optional servers. [Upstream #12845](https://github.com/multica-ai/multica/pull/12845) at `9dd095f962` can ignore a disallowed selection.
- **Reproduce:** Apply the same project removal of server B to agents with A+B and A+B+C. Expect A and A+C respectively, with unchanged base bindings. Reject a stale policy or a foreign selection without returning a default.
- **Retire when:** The upstream resolver passes the server set, identity, stale selection and ceiling fixtures in `server/internal/runpreset` without this helper.
- **Rollback:** Revert the preview helper and tests. This change has no storage, dispatch or launcher hooks.

### S9 · Data-growth guard for issue reads, board and thread rendering

- **Gap:** No upstream test shows that a read path stays flat as a workspace grows. The Playwright performance scenarios need a running server and builds, and the one handler benchmark covers a single facet. An added per-row query, an unvirtualized or blank board, or a thread that mounts every reply passes every default test.
- **Reproduce:** At the pin, apply any `scripts/perf/inject-*.patch` and run the Go and Vitest suites. Nothing fails. With the patch, `scripts/perf/regression-guard.sh --inject` reports all four regressions caught.
- **Retire when:** Upstream ships a guard that fails on the same four injected patches, or the fork stops measuring on the 10- and 1,000-issue fixtures.
- **Rollback:** Delete `scripts/perf`, `server/internal/handler/perf_regression_test.go` and the two `packages/views/issues/components/*.perf.test.tsx` files, then remove this row. No runtime path changes. The guards are opt-in and no required check runs them.

### S10 · Pass granted Workflows write on to managed agent repository tokens

- **Gap:** `managedAgentTokenOptionalPermissions` in `server/internal/handler/github.go` omits `workflows`, so a Managed Bot agent token never carries it even when the GitHub App installation grants Workflows read and write. GitHub then refuses an agent push whose commits add or change a file under `.github/workflows/`.
- **Reproduce:** Serve an installation that grants `workflows: write` and mint a managed agent repository token. The mint request has no `workflows` permission. `TestManagedAgentTokenRequestsGrantedWorkflowsWrite` fails without the patch.
- **Retire when:** Upstream's `managedAgentTokenOptionalPermissions` includes `"workflows": "write"`, or the same test passes on upstream without the patch.
- **Rollback:** Revert the PR. Tokens stop carrying `workflows` and agent pushes that touch workflow files are refused again. No schema or configuration change.

### S11 · MCP `get_issue` returns each file once and the latest comments

- **Gap:** `get_issue` returns the issue's attachment list and root comment summaries side by side, and both carry the full record of every comment file, so each file is sent twice. Its default read lists only root summaries and ignores `comment_limit`, so recent replies in an older thread are not shown.
- **Reproduce:** Serve `get_issue` an issue whose comments carry six files. Each file appears as two full records, and a reply newer than every root is missing from the default result.
- **Retire when:** On upstream without the patch, the same fixture returns each attachment once and the newest comments across roots and replies.
- **Rollback:** Revert the PR. It changes only the MCP read projection, with no schema, API or CLI change. Then check that `get_issue` returns `comment_threads` with full attachment records again.

### S12 · Canonical viewer time zone names for date-bucketed usage queries

- **Gap:** `resolveViewingTZ` in `server/internal/handler/runtime.go` accepts any zone `time.LoadLocation` knows and passes it to Postgres `AT TIME ZONE`. Browsers report CLDR ids such as `Asia/Saigon`, `Asia/Calcutta` and `Europe/Kiev`, which Go resolves through the tzdata `backward` links. A Postgres whose system tzdata ships without those links (Debian 13 moved them to the optional `tzdata-legacy` package) rejects them. Every date-bucketed dashboard and runtime usage query then returns 500, and the Usage page shows zero cost, zero tokens and an empty daily chart while the per-agent leaderboard still has data.
- **Reproduce:** On such a Postgres, `SELECT now() AT TIME ZONE 'Asia/Saigon'` fails with `time zone "Asia/Saigon" not recognized`, and `GET /api/dashboard/usage/daily?tz=Asia/Saigon` returns 500. `TestResolveViewingTZCanonicalizesLegacyAlias` fails without the patch.
- **Retire when:** Upstream canonicalizes or otherwise validates the viewer zone against Postgres, or the same test passes on upstream without the patch.
- **Rollback:** Revert the PR. Viewers whose browser reports a legacy zone id get 500s on the date-bucketed series again. No schema or configuration change.

### S13 · Runtime pool per agent: data model and capability-aware selection

- **Gap:** A task is stamped with its agent's single bound runtime at enqueue, and claims fence on that runtime. The base has no way to grant an agent several runtimes, tag them with capabilities or pick a healthy one, so an offline or full runtime stalls the agent's work.
- **Reproduce:** At the pin there is no `agent_runtime_pool_member` table and no selector. The tests in `server/internal/runtimepool` and `server/internal/service/runtime_pool_test.go` fail to build without the patch.
- **Retire when:** Upstream selects among several runtimes per agent by capability, liveness and load, and the same failover, exclusivity and cross-workspace fixtures pass on it.
- **Rollback:** Revert the PR and run migration 863 down, which drops the table. Nothing on the enqueue or claim path reads it, so no task routing changes.

### S14 · Server-hosted pinned daemon release mirror with SHA-256 checks

- **Gap:** The daemon updater in `server/internal/cli/update.go` reads release metadata from a GitHub Releases API at a fixed upstream repository path. The server has no endpoint that pins one daemon build per target with its SHA-256 digest, so a daemon cannot update from the server it already trusts, and nothing refuses an upstream build. The daemon's auto-update check and server-triggered update only know Homebrew and that public API, and `IsReleaseVersion` rejects stamped builds such as `0.17.0-20261221-0011`.
- **Reproduce:** Request `GET /api/daemon/releases/manifest` with a daemon token. Without the patch it returns 404. `TestManifestListsPinnedVersionTargetsURLAndSHA256` and `TestAssetIsServedOnlyWhenItsSHA256Matches` in `server/internal/daemonmirror` fail without the patch. With `MULTICA_DAEMON_UPDATE_SOURCE=server`, `TestTryAutoUpdate_ServerSourceFollowsTheMirrorManifest` and `TestUpdateViaMirrorRefusesAChecksumMismatch` fail without the patch.
- **Retire when:** Upstream serves pinned daemon builds with digests from its own server, or its updater accepts a configurable release source with the same SHA-256 refusal.
- **Rollback:** Revert the PR. Both endpoints return 404 again and daemons keep their current update source. Unset `MULTICA_DAEMON_RELEASE_MIRROR_DIR`, `MULTICA_DAEMON_RELEASE_SOURCE` and each daemon's `MULTICA_DAEMON_UPDATE_SOURCE`. No schema change.
- **Status view:** `GET /api/runtimes/mirror` returns the pin for workspace members. The Runtimes page compares each mirror-mode machine with it, and Settings shows a read-only mirror card. `TestSummaryShowsThePinWithoutAssetDetails` and `TestRegisterReportsTheUpdateSource` fail without the patch. Reverting it restores the Update button on those machines.

### S15 · Read-only Eco, Balanced and Deep comparison for one agent

- **Gap:** The base shows only an agent's single model and effort. It cannot compare approved tiers on the agent's own runtime, say which tier a work class may use, or explain why a tier is locked, unsupported or stopped, without changing the agent.
- **Reproduce:** At the pin, `GET /api/agents/{id}/run-presets?work=routine` answers 404 for every agent, and the agent's General settings show no comparison. `TestPreviewAgentRunPresets` and `server/internal/runpreset/compare_test.go` fail to build without the patch.
- **Retire when:** Upstream previews per-run presets on the agent's runtime with field sources, limits and denial reasons, and the work-class, quality-floor, evidence-cohort, Balanced-exit, catalog, foreign-tenant and rights fixtures pass on it without this endpoint.
- **Rollback:** The comparison library has no caller until the endpoint lands, so reverting it alone leaves the S8 helper and its tests passing. Once the endpoint and Web view land, first remove the agent's entry under `run_presets` in workspace settings, which returns the endpoint to 404 and hides the section, then revert. The endpoint reads only, so nothing is stored, selected or dispatched.

### S16 · Task-bound agent configuration proposals that change no settings

- **Gap:** An agent run cannot ask for a runtime, model, effort, service tier or argument change that a person can review. Machine credentials are refused on `custom_args` and `mcp_config` writes, and native issue questions carry only option IDs, so a provider switch with an explicit empty argument list and a cleared tier has no typed, validated form bound to the run and its source.
- **Reproduce:** With a task token, `POST /api/agents/{id}/config-proposals` returns 404 on vanilla. The tests in `server/internal/handler/agent_config_proposal_test.go` fail without the patch: a Codex to Claude switch must name the model and clear the tier, `[]` differs from omission, a repeated request returns one proposal, credentials are refused, forged, finished and foreign runs are denied, and the agent and its tasks stay unchanged. A direct-chat run binds to the newest message of its own input and is refused for another agent's or member's chat, and effort and service tier must be listed for the resulting model in the runtime's reported catalog. `multica agent propose-update` has no command on vanilla, and with `MULTICA_AGENT_PROPOSAL_MCP=1` the daemon offers a task-local `propose_agent_update` MCP tool; `agent_config_proposal_origins_test.go` fails without the patch: the CLI and the tool return one proposal for the same change on an issue or a direct chat, and get the same refusals.
- **Retire when:** Upstream lets an agent run record a typed configuration proposal bound to its source comment or chat message that only a person can apply, and the same tests pass against it.
- **Rollback:** Unset `MULTICA_AGENT_PROPOSAL_MCP` to stop offering the tool, or revert the CLI and tool PR alone; the endpoint and pending proposals stay. Only full retirement of S16 reverts the endpoint PRs and runs migration 990001 down, which drops pending proposals. No agent setting, task or question depends on the table, and native questions and manual settings are untouched.

### S17 · Select one eligible preset for one task and refuse unsafe launch settings

- **Gap:** The base cannot choose, for one task, the single approved tier its work class allows on the agent's own runtime, with the quality cohort and reason behind it. It also cannot tell whether the agent's stored sandbox and compact limit stay within a preset's ceiling, so a cheaper tier could not be scoped safely.
- **Reproduce:** At the pin, `server/internal/runpreset` has no `Classify`, `Bind` or `CheckLaunch`, and `reserve_test.go` and `launch_test.go` there fail to build without the patch. With a `CheckLaunch` that accepts everything, the over-cap compact limit, overprivileged or unset sandbox, conflicting control, unknown flag or config key (including `windows.sandbox`), profile and extra writable root cases fail.
- **Retire when:** Upstream selects one per-task preset on the agent's runtime from trusted work markers and quality evidence, and refuses launch settings outside the preset ceiling, and the protected-precedence, Balanced-exit, single-canary, stopped-or-nonzero bootstrap evidence, foreign-cohort, catalog-denial and launch-allowlist fixtures pass on it without this code.
- **Rollback:** The selection and launch-check functions have no caller, so revert the PR. The S8 and S15 helpers and their tests keep passing, and nothing is stored, claimed or launched differently.

### S18 · Reserve one approved run preset for one queued issue task

- **Gap:** The base can only change an agent's model for every later run. It cannot record, before claim, which approved tier one task should use, the work class and quality cohort that justified it, or when that choice lapses, so a cheaper tier cannot be scoped to one task.
- **Reproduce:** At the pin there is no `agent_task_run_preset` table, and `server/internal/service/run_preset_reservation_test.go` fails to build without the patch. With the `CheckLaunch` call removed from `ReserveRunPreset`, the overprivileged, conflicting and over-cap launch cases write a reservation.
- **Retire when:** Upstream records a one-task preset selection before claim with its revision and provenance, and the launch-check-before-write, single-canary, duplicate, stale-policy, stale-tier, archived-agent, selector-revocation, scope-change, reassignment, expiry, cancellation and rerun fixtures pass on it without this table. It builds on S17.
- **Rollback:** Set `run_preset_reservations` to false in workspace settings. New reservations are refused and existing ones read as `disabled`. Then revert the PR and run migrations 990003 and 990002 down, which drop the issue index, the scope trigger on `issue` and the table. Revert S22 first; without it no claim or launch path reads the table, so no task runs differently.

### S19 · Fork changelog on `/changelog` and build version readback

- **Gap:** Upstream `/changelog` lists only upstream releases from the site dictionary, so a fork deployment cannot show which changes are its own, which build is serving, or when an upstream release was taken. `/health` reports only the commit, not the build version. The previous fork carried this as a generated `entries.json` read by `/changelog`; this row ports it in stages.
- **Reproduce:** At the pin, `/changelog` renders no fork release and no build stamp, and `GET /health` has no `version`. `apps/web/app/(landing)/changelog/page.test.tsx` fails without the patch.
- **Retire when:** Upstream renders deployment-specific release notes from build data, or the fork carries no delta. Remove it with S0 otherwise.
- **Rollback:** Revert the PRs. `/changelog` shows upstream releases only and `/health` drops `version`. No schema or configuration change; the generated `.fork-changelog/` file is git-ignored.

### S20 · Gated qualification build of server, web and CLI from one commit

- **Gap:** Upstream builds images only from release tags, on hosted runners, into the stock `multica-backend` and `multica-web` packages. Nothing builds a main commit on a dedicated runner and records one commit, two image digests and a checksummed CLI as a single candidate.
- **Reproduce:** Merge to `main` at the pin. No workflow builds images, and no record ties a commit to image digests and a CLI checksum. `node --test scripts/cd-qualify.test.mjs` fails without the patch.
- **Scope:** `.github/workflows/cd-qualification.yml`, `scripts/cd-qualify.mjs`, `deploy/cd/cli.Dockerfile`, `Dockerfile` and `Dockerfile.web`. Off until repository variables name the repository and the runner label. It builds the commit of protected `main` that a deployment slot chose (S24) and, by manual run from `main`, the commit named in the run, if `main` contains it; nothing builds on a push. The web image skips the type check that CI already did. Manual runs and reruns need a listed actor. It reuses an image already published for the commit, and stops when an unexpired record for the commit exists. Images go to `<repository>-backend` and `<repository>-web`, never to release packages. One builder per runner keeps its BuildKit cache (Go, pnpm and Next.js cache mounts) between jobs, the server and web images build at once, and the CLI is extracted from the server image, so the stock `Dockerfile` stamps `main.buildCommit` and `Dockerfile.web` declares the cache mounts. Only a record from a successful run counts as already qualified, so a cancelled run can be retried. Server, web and CLI carry one sortable version, `<release>-<YYYYMMDD-HHMM>`: the release tracked in `apps/web/package.json` and the commit time in ICT. It does not deploy.
- **Retire when:** Upstream ships a main-commit build that records the same tuple on a runner the fork controls.
- **Rollback:** Unset `CD_QUALIFY_REPOSITORY` to stop runs, then revert the PR. Published package versions stay until an administrator deletes them. Release builds and CI are unchanged.

### S21 · Stage only signed, approved daemon releases without installing them

- **Gap:** Upstream self-update follows the latest GitHub release (`cli.FetchLatestRelease`) or a binary replaced on disk. An installation cannot restrict itself to a release its administrator approved. Nothing reads a signed, expiring approval with replay protection, and no fetch path stages a verified binary while leaving the live executable untouched.
- **Reproduce:** At the pin, `server/internal/daemon/releasechannel` does not exist. With the tests from this change and a stub `Stage`, `go test ./internal/daemon/releasechannel` fails every case.
- **Retire when:** Upstream verifies a signed, expiring release policy with generation replay protection, pins and quarantine, and stages the approved binary without installing it, so the same tests pass against upstream code.
- **Rollback:** Revert the PR. The package has no callers, so no runtime path, schema or configuration changes. Delete any `channel-state.json` and `*.staged` files an administrator created in the private state directory.

### S22 · Freeze a reserved run preset at claim and refuse lapsed or unsupported claims

- **Gap:** The base claim hands a task to any daemon with the agent's current settings. It cannot recheck a task's preset reservation when the task is claimed against one consistent read of scope, policy and selector, pin it to that claim attempt so a redelivery or retry cannot change the tier or reserve its budget again, refuse a daemon that cannot apply it, or keep reserved work from starting on other settings once the check is gone.
- **Reproduce:** At the pin there is no `agent_task_run_preset_attempt` table, and `server/internal/service/run_preset_claim_test.go` and `server/internal/handler/run_preset_claim_test.go` fail to build without the patch. With the `FreezeRunPreset` call removed from `finalizeClaimDelivery`, both claim paths deliver a reserved task to a daemon without `run-preset-v1`, deliver a lapsed reservation, and deliver a reserved task on the agent's own settings once run presets are switched off or the agent's policy is removed. With scope, policy and selector read in separate statements, a commit placed between them by `TestClaimRunPresetNeverMixesPolicyAndSelectorAcrossACommit` delivers a task that neither state allows. Without the start guard, `TestRunPresetAttemptRollbackFencesPendingWorkAndKeepsReceipts` starts a reserved task that has no attempt.
- **Retire when:** Upstream rechecks a one-task preset at claim on the runtime and batch paths, stores one immutable snapshot per claim generation, reserves a task's budget on its first attempt only, refuses lapsed reservations, switched-off presets and daemons that cannot apply them before launch, never starts reserved work without its attempt, and the commit-placement, rollback, legacy, duplicate-claim, stale-generation, redelivery-budget, cancellation, scope-change, replaced-preset, lost-rights, expiry, opt-in-off, removed-policy and concurrent-issue fixtures pass on it without this code. It builds on S18.
- **Rollback:** Set `run_preset_reservations` to false in workspace settings. New reservations are refused, and each task that already holds one is failed before launch at its next claim instead of running on the agent's settings. Reservations and attempts stay as written. The code can then be reverted: the start guard from migration 990004 stays in the database and keeps any reserved task without an attempt for its claim from starting. Migration 990004 down refuses while any attempt or pending reserved task exists, so receipts are kept; it removes the guard and the table only when neither remains. No daemon advertises `run-preset-v1` yet, so no task runs with a preset.


### S23 · Run a workflow step on the run preset tier it names

- **Gap:** A workflow step can name a handler and instructions but not the compute its run uses. Every run of an agent uses the agent's one stored model and thinking level, so a routine step and a protected step cost the same unless the workspace keeps several copies of the agent. The stored `run_presets` policy (S17) has no caller that applies a tier.
- **Reproduce:** At the pin, `PUT /api/issue-workflows/{id}/handoffs/{status}` drops `preset`, and a claimed run of a step-bound task carries the agent's own model. `server/internal/runpreset/step_test.go`, `server/internal/issueworkflow/preset_test.go` and `TestWorkflowStepPresetPicksTheRunModel` fail without the patch.
- **Scope:** A step that runs an agent stores `preset` (`eco`, `balanced`, `deep`). At claim, a task bound to that step gets the tier `BindWork` picks for the step's work class on the agent's own runtime, when the workspace sets `run_preset_steps`, the agent has a policy, the runtime catalog lists the model and level, the model is in the agent's own lab (`agentreview.LabForModel`), and the task has no reservation. Only model and thinking level change. `multica workflow handoff set --preset` sets it.
- **Retire when:** Upstream lets a workflow step choose a per-run model tier on the handler's own runtime, and the step, work-class and opt-in fixtures pass on it without this code.
- **Rollback:** Set `run_preset_steps` to false; claims use the agent's own settings again. Then revert the PR. Stored `preset` fields are ignored.

### S24 · Owner-gated deployment of a qualified commit by digest, with readback and rollback

- **Gap:** Upstream ships images and leaves deployment to the operator. Nothing deploys a commit only after an owner approved it, only by the image digests a trusted qualification run recorded, never building on the target host, and then reads the target back and restores the predecessor when it fails. Nothing notices a deployment made outside the runner.
- **Reproduce:** At the pin, no workflow deploys. `node --test scripts/cd-deploy.test.mjs` fails 16 of 19 cases against a stub that admits everything.
- **Scope:** `.github/workflows/cd-deploy.yml`, `scripts/cd-deploy.mjs` and the last-green base in `.github/workflows/ci.yml`. Off until repository variables name the repository, the owners, the runner label and names, and the host config path. Slots at 06:17, 14:17 and 22:17 ICT are off until `CD_SCHEDULE` is `on`. GitHub starts timers hours late, so any finished CI run or an hourly timer may serve a slot, and all of them choose the same commit: the newest one of `main` with green CI when the slot started. So that green covers the whole tree, a `main` push run in `.github/workflows/ci.yml` filters paths against the last green push run, not the previous push, and runs every scope while there is none. A slot tries a commit once. It builds nothing when the host already runs that commit, when no file that the images copy changed, or when deployments are suspended; otherwise it builds the commit once (S20) and deploys it. It deploys only what an owner merged; any other merge stops with a notice holding the one command an allowed actor runs. Manual runs and reruns need a listed actor, and the deploy job rechecks this on every attempt. Manual runs default to a dry run. It admits only an unexpired record from a successful `cd-qualification.yml` build of protected `main` for that commit (S20), pulls the two recorded digests, starts them with `--no-build` and reads back the health commit and both running digests, then observes. A second job on the same runner reads the host back after the deploy job ended, recreates dead containers once from the same digests, and fails if they had stopped serving. A pull request that changes these files rehearses this on a throwaway hosted runner with two recorded releases (`scripts/cd-rehearse.mjs`), including the job-end cleanup, and reports how long requests fail during a cutover. `deploy/cd/proxy` holds an optional proxy that keeps requests waiting while the containers are replaced. A cutover uses it only when the host config names its state directory; the rehearsal starts it and accepts no lost request in ten cutovers. A cutover starts only when the host state marker is clear and matches what the host runs; a mismatch suspends deployments. The candidate must descend from the running commit. New migrations need a host backup command first and block rollback; otherwise a failed cutover restores the predecessor by digest. A successful one removes images of older releases from the host and keeps the live and the previous one. Any failure suspends until an allowed actor dispatches with `adopt`. Host commands, paths and the health URL come from a private host config file.
- **Retire when:** Upstream ships an owner-gated, digest-pinned deployment with readback and rollback that the fork can point at its own host.
- **Rollback:** Unset `CD_SCHEDULE` to stop slots or `CD_DEPLOY_REPOSITORY` to stop all runs, then revert the PR. The host keeps its state directory and its last `images.yml`; the host's own Compose files are unchanged.

### S25 · Requeue transient provider rejections after a bounded, persisted cooldown

- **Gap:** A task rejected with HTTP 429, 503 or 529 fails terminally and waits for a person to rerun it.
- **Reproduce:** Fail a running issue task with `API Error: 529 Overloaded`. No retry task is created.
- **Retire when:** Upstream retries these rejections with a bounded delay and this reproduction passes without the patch.
- **Rollback:** Revert the PR. It adds no schema. Retries already deferred stay in the task table and still run once when due; cancel them to stop that.

### S26 · Drain a daemon without interrupting running tasks, so a successor claims at once

- **Gap:** Upstream replaces a daemon by stopping it, which waits for or cancels its running tasks, or by pausing every claim on the host. A long task then delays all new work, or is killed by the restart. Nothing lets the old process keep its tasks while a new one claims, and two daemons of one profile cannot share the host task limit.
- **Reproduce:** At the pin, `multica daemon drain` does not exist and the daemon has no `/drain` endpoint. With the tests from this change and a stub that never pauses claims or reserves slots, `go test ./internal/daemon -run 'Drain|Successor'` fails.
- **Scope:** `server/internal/daemon/drain.go`, the `/drain` health route and `multica daemon drain [--cancel] [--wait]`. A drained daemon stops claiming, keeps heartbeating and reporting terminal results, releases the profile lock and exits once no task, held task ID or pending terminal report is left. Its held task IDs go to a small ledger file. The successor leaves that many slots free, keeps those tasks out of its claim recovery, and the old daemon leaves the shared runtimes registered. A drain defers, with claiming still open, while a claim is in flight or claim recovery is pending. Linux under the generated systemd unit needs `KillMode=process`, written only when `MULTICA_DAEMON_ROLLING_DRAIN=1` is set, and the drain is refused unless systemd's effective value says so; launchd and Windows refuse the drain. Nothing calls it automatically.
- **Retire when:** Upstream drains a daemon while keeping its tasks and shares the host task limit between the old and the new process.
- **Rollback:** Do not run `multica daemon drain`; the endpoint and command are inert otherwise. If a drain has begun and no successor holds the profile lock, run `multica daemon drain --cancel` to resume claiming. Unset `MULTICA_DAEMON_ROLLING_DRAIN` and rewrite the unit to restore the default `KillMode`. Revert the PR; delete a stale `.drain/v1/*/ledger.json` under the workspaces root, which a dead PID already ignores.

### S27 · Block an in-progress issue when its transient retries run out

- **Gap:** When a run keeps failing on a timeout, a provider network error, a provider 429/503/529 rejection or a lost runtime connection until no retry is left, the sweeper moves the in-progress issue back to `todo` with only a comment, and the daemon report path leaves it `in_progress` with nothing running. Either way the work stops without saying so.
- **Reproduce:** At the pin, `server/internal/service/exhausted_retry_block_test.go` fails: the issue ends as `todo` or `in_progress`, not `blocked`.
- **Scope:** Only exhausted transient failures of an issue run on an effectively `in_progress` issue. An issue with an unfinished run, an enabled wakeup, an unanswered question or an open blocker keeps its status. The system comment names the failure class, the attempt count and the next action.
- **Retire when:** Upstream marks an issue with exhausted transient retries as blocked, or another state that needs attention, and the fixtures pass on it without this code.
- **Rollback:** Revert the PR. Issues already set to `blocked` keep that status until someone moves them.

### S28 · Cap the handoff note an issue write can queue at 4,000 bytes

- **Gap:** The `handoff_note` of an issue update has no size limit and is replayed into the run prompt on every resume.
- **Reproduce:** At the pin, `server/internal/handler/handoff_note_cap_test.go` fails: a note above 4,000 bytes is accepted and stored whole.
- **Scope:** A member's note above 4,000 UTF-8 bytes is refused with 400, so it is never cut. An agent's note is shortened from the middle on rune boundaries, keeping its start and end. Notes the server composes for wakeups and app decisions keep their own budgets.
- **Retire when:** Upstream bounds the handoff note at write time without cutting a person's text.
- **Rollback:** Revert the PR. Stored notes are unchanged either way.

### S30 · Workspace run admission gate: pause, unchanged, answered head, run cap and WIP cap

- **Gap:** Upstream has no workspace switch that stops agent runs, and nothing refuses a run whose input did not change. An agent can be woken again for a pull request head it already answered, an issue can draw runs without limit, and an agent can hold any number of started issues.
- **Reproduce:** Set `settings.dispatch` to `{"paused": true}` on a workspace and assign an issue to an agent. A run is queued. `go test ./internal/service -run 'TestAdmit|TestRunAdmission'` fails without the patch.
- **Scope:** One gate, `admitIssueRun`, beside the Triage door on the issue, mention, wakeup and auto-retry enqueue paths; its check and the insert share one transaction. A pause also stops issue-less runs (autopilot run-only, automated chat turns). Off unless `settings.dispatch` is an object, and each rule in it has its own setting that is off until set: `paused`, `unchanged`, `head_answered`, `run_cap_7d` and `wip_cap`. A declined one-time wakeup (a one-time rule or a timeout wake) is kept and asked again until it may run; a declined repeating one is dropped. A person's own @mention or "wake now" always passes; an agent's does not. Declines are counted by reason in `multica_run_admission_declined_total`. People pause and resume from the app (a banner in the web and desktop shell, and Settings > Workspace) and with `multica workspace pause` / `resume`; these write only the three pause keys over the existing workspace update. This one gate replaces the run budget, weekly run guard, ping-pong breaker, review-loop guard and WIP cap units below.
- **Retire when:** Upstream refuses the same runs with an equivalent workspace policy.
- **Rollback:** Remove `dispatch` from workspace settings to stop every decline, then revert. No schema change.

### S31 · Set up a working workspace from an existing one with one command

- **Gap:** A new workspace has no agents. Copying a squad into it needs an agent there first, and that agent can stop to ask which runtime to use, so setup needs manual steps and has no time limit.
- **Reproduce:** `multica workspace setup --help` shows the parent help instead of a setup command. On a new workspace, **Import squad** offers no agent to run the import.
- **Scope:** CLI only, over existing endpoints. Every runtime is checked before the first write. The command copies enabled skills, agents and squads, points mentions at the copies, and waits for one check issue. Environment variables, MCP and runtime configs are listed, never copied; context needs a flag. `--resume` reuses items by name.
- **Retire when:** Upstream can create a workspace with working agents from an existing one without an agent-led import.
- **Rollback:** Revert the PR. Workspaces it created are ordinary workspaces and stay usable.

### S32 · Give a detected server a link only when its port answers HTTP or HTTPS

- **Gap:** Every detected listener is given an `http://localhost` URL, so a database is offered as a web page and, with the tailnet bridge on, is reachable from the tailnet.
- **Reproduce:** At the pin, `server/internal/daemon/localenv/probe_test.go` does not build; with only the old URL line, a listener that closes on an HTTP request still gets a URL.
- **Scope:** Detected listeners only. The daemon sends one GET on loopback over TLS, then plain HTTP; any status counts and redirects are not followed. Other ports stay listed with no URL. Declared environments and the bridge address are unchanged.
- **Retire when:** Upstream gives a detected listener a URL only after it answers as a web server.
- **Rollback:** Revert the PR. Detected listeners get `http://localhost` URLs again.

### S33 · Stop Eco from trusted outcomes and refuse stopped Eco at claim

- **Gap:** The base has no record of how cheaper-tier work was judged. A reservation could only take quality evidence from its caller, so nothing proved where the counts came from or who recorded them, nothing kept a cohort stopped once its quality fell, and a task reserved on Eco before the fall was still delivered on Eco.
- **Reproduce:** At the pin there are no `agent_task_run_preset_outcome` or `run_preset_eco_stop` tables, and `server/internal/service/run_preset_outcome_test.go` fails to build without the patch. With the Eco recheck removed from `RunPresetState`, `TestClaimRefusesPendingEcoOfAStoppedCohort` delivers a stopped cohort's Eco task on the runtime and batch paths. Without the shared cohort lock at claim, `TestRunPresetOutcomeSerializesWithAPendingEcoClaim` delivers Eco before a tripping outcome commits.
- **Retire when:** Upstream derives per-cohort quality from outcomes recorded by an authorized member, one per logical task, persists a stop from the first decision until an authorized reset, refuses stopped or unverifiable pending Eco at claim, and the boundary, duplicate, rerun, untrusted-recorder, reset-privilege, other-cohort, protected-Deep, serialization and rollback fixtures pass on it without this code. It builds on S21.
- **Rollback:** Set `run_preset_reservations` to false in workspace settings. New reservations are refused and every pending reservation, Eco included, is failed before launch at its next claim. Outcomes, stops, reservations and attempts stay as written. Revert the code; reservations then take no Eco evidence, so routine work binds Balanced unless an admin authorizes the single canary. Migration 990016 down refuses while any outcome or stop exists, so quality history is kept.

## Classified, not carried

These units were classified alongside the ledger and stay out of this fork.

| Unit | Verdict |
| --- | --- |
| CI flake triage and rerun | plugin-ci-rerun |
| Write-ahead merge-owed fence beside PR reconciliation | drop |
| Large in-tree guard package (replaced by S4a-1, S4a-2 and S4b) | drop |
| Forked daemon self-update scheduler (upstream self-update is used) | drop |
| Pinned CI rerun broker | drop |
| Ask and approval guard handlers | drop |
| Automatic routing handlers | drop |
| Passkey approval gate | drop |
| Run budget handlers | drop |
| Weekly run guard | drop |
| Ping-pong breaker | drop |
| Review-loop guard | drop |
| Work-in-progress caps | drop |
| Member-owned sweep | drop |
| Agent decision engine | drop |

One more candidate has no verdict and is not counted: conditional GitHub
requests with a rate-limit floor. It needs its own approval and a row when it is
approved. The server-hosted daemon release mirror was approved and is row S14, and
the fork changelog is row S19.

## Architecture C check

Each group's public share is computed separately and must stay below 33%.
`Ratio` is public planned divided by classified, rounded to one decimal. `pass`
means below 33%, `revisit` means at or above 33%, and `gap` means no table in
this file gives every unit its own verdict. A count must come from unique
units with individual verdicts, so the check derives the feature-row counts
from the two tables above and requires `gap` for every other group.

| Group | Unit | Public delivered | Public planned | Classified | Ratio | Result |
| --- | --- | --- | --- | --- | --- | --- |
| Feature rows | Ledger row or classified unit | 3 | 32 | 47 | 68.1% | revisit |
| PRs | Merged PR to this fork | 3 | 23 | gap | gap | gap |
| Tree entries | Top-level repository entry touched | 3 | 11 | gap | gap | gap |
| Clusters | Feature area | 3 | 11 | gap | gap | gap |

- **Feature rows:** 32 ledger rows plus the 15 units classified above, each counted
  once. A handler family counts as one unit. S0 is counted. Rows in the previous
  fork's ledger have no individual verdicts, so they are not counted.
- **PRs:** this fork had no merged PR before S0. The previous fork's PRs have no
  individual verdicts.
- **Tree entries (unverified estimate):** 11/48 = 22.9%. The previous fork's delta
  touches 47 top-level entries, and none of them has a verdict. The planned public
  rows touch `FORK-FEATURES.md`, `scripts`, `server`, `packages`, `apps`,
  `.env.example`, `.github`, `.gitignore`, `Dockerfile.web`, `UPSTREAM_VERSION` and
  `deploy`.
- **Clusters:** The eleven public areas are collaboration (S6), workflow and GitHub
  coordination (S1, S4a-1, S4a-2, S4b, S5a, S7, S10), the fork ledger and its
  evidence tooling (S0, S9), agent execution settings (S8, S13, S15, S16, S17, S18, S22, S23, S28, S33), run failure recovery (S27), MCP reads (S11),
  usage analytics (S12), daemon release distribution and handoff (S14, S21, S26), the fork changelog (S19), build qualification and deployment (S20, S24) and run admission (S30). The previous fork lacks per-area verdicts, so the
  denominator remains unknown.

## Evidence reuse

A PR can reuse performance and access-control evidence only when it changes no
runtime path (`server/`, `apps/`, `packages/` or migrations), as shown by
`git diff --stat <merge-base>..HEAD`, and only by citing a published measurement
for its base. Otherwise, it measures on the 10- and 1,000-issue fixtures and
repeats the allow, deny and cross-workspace checks. When neither is available,
the evidence is reported as partial. `scripts/perf/regression-guard.sh` (S9)
runs the read, board and thread checks on those fixtures, and
`scripts/perf/compare-reports.mjs` compares a head report with its base. S0 adds this file and
`scripts/check-fork-features*.mjs` only. No base measurement exists to cite yet,
so its performance and access-control evidence is partial.
