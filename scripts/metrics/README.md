## v2-scorecard (RC-146)

Deterministic, zero-LLM scorecard for ReCheese V2: matched USD per default-branch delivery and per closed issue, issues, runs and tokens per delivery, Product/Meta/Unknown share, distributions, waste, cache hit by (model, agent), WEI, plus the Doop #264/#265/#269/#270 baseline. Python 3 stdlib only.

### Use

```sh
# live, read-only (multica CLI + gh api); ~15 s, ~750 CLI calls for 173 issues / 1.1k runs
python3 v2_scorecard.py collect --gh gh --out snapshot.json   # schema rc146-snapshot/1; r2 adds PR base/default branch
# offline replay, byte-identical for the same inputs; ~0.15 s
python3 v2_scorecard.py report --snapshot snapshot.json --pricing pricing/model_prices.json \
  --pricing-meta pricing/provenance.json --format all --out scorecard
# -> scorecard.md (full), scorecard.digest.md (RC-114, 3 lines, empty = silent), scorecard.rc50.txt (RC-50 cohorts),
#    scorecard.rc50-tasks.tsv (RC-50 task/attempt join, one row per run usage row)
python3 -m unittest -v test_v2_scorecard
```

`--asof` moves the window end (default: snapshot `captured_at`). Thresholds and WEI targets are flags (`--help`).

### Rate provenance

`pricing/model_prices.json` = `cheese-work/sub2api` `main` @ `a0398a7a8e620b8cc4ef107b9acee8846fb9983a`, path `backend/resources/model-pricing/model_prices_and_context_window.json`, git blob `1a82a7e111c0ffbf1075cb3ff7985926e01a65de`, sha256 `83a60390565102cbdb9cfd963a7c8e6cd62ced1ed980642940d879235317ed13`, 229 entries. Refreshed for RC-663: the RC-146 r3 pin had no `claude-sonnet-5-6` or `claude-opus-5-6`.

### Pricing rules

- Exact model id. Only routing prefixes are stripped (`custom:<route>:`, `<provider>/`); never a sibling or tier fallback.
- Row USD = Σ tokens × rate over input, output, cache_read, cache_write. A non-zero class with a null rate makes the row unpriced (`missing-rate:<class>`). A rate of 0 is a real rate.
- Run pricing: priced / partial / unpriced / unmetered (terminal run with no usage rows). Unpriced tokens are listed per model, never added as $0. Server `cost_usd_ticks` is ignored and reported as a false-zero check.
- Display: `$x` exact, `≥ $x` lower bound (some tokens unpriced), `UNPRICED` (no tokens priced). RC-50 lines carry `pricing=priced|partial|unpriced` with `usd=<exact>`, `usd=UNKNOWN usd_matched=<lower bound>` or `usd=UNPRICED`; the totals line has `usd_total=UNKNOWN` while any token is unpriced. A real zero rate stays `pricing=priced usd=0.0000`.
- Cache hit everywhere: `cache_read / (input + cache_read + cache_write)`. Each rate is paired with cache-read, cache-write and matched cache USD over fully priced rows; unpriced cohorts show `UNPRICED`; empty denominators show n/a.
- Neon check: `pricing/neon-check/` lists sub2api `main` and all 12 open PR heads at 01:14 ICT Dec 20, each with 0 `neon` keys. `gemini-4-neon-high` stays UNPRICED.

### Attribution and windows

- Runs: union of `agent tasks` (cursor-paged, all agents, includes chat) and `issue runs` (every issue), deduped by run id. In-flight runs are excluded from cost.
- PR links: Multica PR links ∪ `metadata.submission_pr` (URL only; all other metadata is dropped). An umbrella issue is dropped when its child is linked to the same PR (no shared parent). PRs are deduped by `owner/repo#n`.
- Merge time: GitHub `merged_at` (`gh api`). If GitHub denies access, the Multica snapshot time is used and the PR is listed as unverified.
- Delivery = GitHub-confirmed merge into the repo default branch (`base.repo.default_branch`). Every per-PR figure (USD, runs, tokens, issues, touches, first pass, distributions, comparisons, WEI) divides by deliveries only. Non-default-branch merges and merges GitHub will not show us are listed as excluded with their attributed cost and never enter a denominator.
- Overlap: an issue linked to several deliveries puts its runs in each. The report lists shared runs per PR and the shared pairs; per-PR costs must not be summed.
- Per-PR cost: terminal runs on linked issues with `completed_at ≤ merged_at`.
- Closed issue: status `done` now, last transition to `done` inside the window (reopen clears it).
- Windows: half-open, rolling 7 days ending at `asof`, plus last 24 h vs prior 24 h at the same ICT time of day.

### Product / Meta / Unknown (RC-51 G4)

Product = issue project title matches `cooper|erus|mmonetize|tevo` (`--product-pattern`); Meta = any other project; Unknown = chat/non-issue runs, issues without a project, or projects missing from the snapshot. Shares use measured agent seconds (`completed_at − started_at`, each concurrent run counted) and delivery counts; Unknown stays in the denominator; target ≥ 80% (`--product-target`).

### RC-50 task join

`scorecard.rc50-tasks.tsv` joins run id, attempt, issue, category, agent, status, timing, provider, model and token counters per usage row. V2 run records carry no effort or preset revision, so both are written `ABSENT`; unmetered runs write `ABSENT` provider, model and tokens. `rc50 agent_config` lines give each agent's current model and thinking level at capture time, labelled as not per-run.

### WEI normalization (0–100)

| Part | Weight | Score | Denominator |
|---|---:|---|---|
| Cost | 40% | 100 at ≤ $5 per delivery, 0 at ≥ $50, linear in log10 | all matched USD in window ÷ deliveries; n/a if token coverage < 95% |
| Throughput | 30% | 100 × (deliveries/day ÷ 5), cap 100 | window days |
| Reliability | 20% | 100 × (1 − fail% ÷ 25%), floor 0 | failed ÷ terminal runs |
| Balance | 10% | 100 × (1 − top-agent share) ÷ (1 − 1/n) | all token classes, n = active agents |

WEI is n/a when any part is n/a; there is no partial index.

### Privacy

The snapshot keeps ids, identifiers, statuses, timestamps, model names and token counts only. Run outputs, comment bodies, emails, titles and free-text metadata are never written (tested).

## Daily delivery metrics (RC-663)

`metric_points.py` turns a scorecard snapshot into `metric_point` rows: one per metric, maker and ICT day, upserted, so a re-run never duplicates. Read them with `GET /api/dashboard/metrics?since=2026-12-19&until=2026-12-26`. `value: null` means "no data", never 0.

| Metric | Meaning (over the day's default-branch merges) |
|---|---|
| `usd_per_merged_pr` | Priced USD per PR; null unless every usage row is priced and every started run has usage |
| `usd_per_merged_pr_lower_bound` | The priced part only (sum per priced row) |
| `runs_per_merged_pr` | Runs on the linked issues up to the merge |
| `wasted_usd_pct` / `..._priced_only` | Failed and cancelled USD share; the second is set when the first cannot be; both null when none of the waste has a price |
| `hours_start_to_merge` | Median hours from issue start (first `in_progress` or first run) to merge |
| `reverted_or_reopened_pct` | PRs reverted by a default-branch PR, or whose issue left `done`, within 7 days of the merge (the daily job recomputes the last 8 days, so recent values are provisional) |
| `priced_coverage`, `unmetered_runs`, `merged_prs`, `pr_share` | Context to read beside the values |

An issue with several PRs has its runs counted on each merge day, so daily costs must not be summed.

Maker comes from the PR body, then the branch name matched to a run id: `v2` (`Agent: … Requested by: … Issue: RC-n`, or a run-id branch), `orca` (names an Orca tool, chat, workspace or worktree), `v1` (`CHE-n` issue line), else `unknown`. Run and token figures are recorded only for `v2`.

### V1 history

V1 days (17 Nov to 16 Dec 2026) are loaded once from the daily totals CSV attached to RC-663, using its `run-record` maker rule. The CSV and the query that made it are not kept in this repository. Empty cells stay "no data". `metric_points.py` refuses days before 2026-12-17 so it cannot overwrite them.

```sh
python3 import_v1.py v1-daily.csv --workspace-id <workspace uuid> --apply
```

### Orca totals

The Orca coordinator drops one file per ICT day into `~/.local/state/metric-points/orca-mac/` on E5, then the next job run reads it. Unknown amounts are `null`, not 0.

`orca-mac-2026-12-26.json`:

```json
{"schema": "orca-mac/1", "date": "2026-12-26", "merged_prs": 4, "usd": 31.5, "wasted_usd": 2.1, "runs": 12}
```

### Daily job (E5)

No model calls. Writes through `podman exec` into the self-host Postgres. Needs `gh` logged in (read access) and the Multica CLI logged in for the user running it.

```sh
mkdir -p ~/.local/lib/metric-points && cp -r scripts/metrics/. ~/.local/lib/metric-points/
cp scripts/metrics/metric-points.{service,timer} ~/.config/systemd/user/
systemctl --user daemon-reload && systemctl --user enable --now metric-points.timer
# one-off baseline
~/.local/lib/metric-points/metric-points.sh --day 2026-12-19 --day 2026-12-20 --day 2026-12-21
```

Rollback: `systemctl --user disable --now metric-points.timer`, then revert the PR; the table can stay.
