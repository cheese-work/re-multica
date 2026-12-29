### tool-output-savings · Report how much tool output a run kept out of the model context

- **Status:** delivered
- **Verdict:** public
- **PR:** #126
- **Gap:** `tool-output-spool` and the entries built on it cut tool results, but nothing shows whether a run saved text or read most of it back.
- **Reproduce:** Run `TestTaskUsageIncludesToolOutputCounts`. An authorized run read shows four counters alongside provider usage.
- **Scope:** The daemon logs the spool counters at the end of a run and reports results cut, characters removed, characters read back, and repeated cut calls through task usage. The server stores one snapshot per run. Old daemons and runs that never finish reporting omit the field. Calls to managed MCP servers are not checked for repeats. Events the spool cannot record are outside this measurement.
- **Retire when:** Upstream reports the size of tool results per run.
- **Rollback:** Revert the read and report changes. The nullable column can stay during an application rollback.
- **Upstream checked:** 032c517c3afb5dcfbcc3b1aa3de9e6292e2db22f 2026-12-29; nearest: none (searched: tool output spool, tool output metrics); lacks: run-level spool counts on the usage read.
