# Issue time estimates

Python 3, standard library only. No model, table, dispatch hook or scheduled job.
Use the authenticated `MULTICA_CLI_PATH`. Collect explicit project UUIDs only:

```sh
python3 scripts/issue-estimate.py collect PROJECT_UUID > source.json
python3 scripts/issue-estimate.py replay source.json > replay.json
python3 scripts/issue-estimate.py record source.json ISSUE_UUID
python3 scripts/issue-estimate.py record source.json ISSUE_UUID --write
```

Call collect/record at the first run, and again after completion. Keep one writer
per issue. `record` previews by default; `--write` stores `time_estimate_v1` in
issue metadata as a JSON string and never posts comments. Decode this string before reading fields. An existing forecast is preserved on
retry. History-based first-run reconstruction is explicitly marked. No lifecycle
hook is installed: callers must invoke the command. Remove the script to stop;
existing metadata remains readable and can be deleted with issue metadata delete.

Forecast fields are `agent_hours.p50/p80`, in hours, plus sample count and status.
Actual values and first completion timestamp sit alongside the immutable forecast.
Project page consumers must check `status == estimated` before displaying a range.
Elapsed forecasts are locked off: they failed the first replay. A later replay
cannot silently enable them. Price is always `no price data`; zero is never inferred.
Fewer than 20 comparable completions yields `not enough data`.

Comparable means same current project, with first completion strictly before the
first started run. Use the last 40 completions and, once 20 are available, the
last 40 matured actual / raw-median ratios. Each forecast retains its raw
median as `base`, so calibration never feeds its own corrected line back in. All parameters were fixed before the
first replay. Weekly UTC summaries report both quantile coverages, median
multiplicative miss and absolute error. Only metrics with at least 20 scores and
70–90% P80 coverage pass; ties count as under the line.

Agent time is the union of run intervals, clipped at first completion, including
failed/retried runs. Parallel runs do not double count. Incomplete intervals are
unknown, not zero. Elapsed time starts at first run. First completion is the endpoint
even for reopened issues; later work is not included. Collected open outcomes are
reported separately and never treated as successes. Cancelled unfinished work is
also counted there. Replay coverage is conditional on observed completion, not a
promise about still-open work. Project moves can restate cohort membership because
historical project membership is unavailable. Off-platform work is unmetered.

Collection uses at most three concurrent CLI requests, follows issue pagination,
and fails on truncated timelines, repeated pages or request errors. Raw collection
contains only IDs, project IDs, run times and status events. Keep real workspace
data out of Git; use synthetic fixtures in tests. Run the guard with
`node --test scripts/issue-estimate.test.mjs`.
