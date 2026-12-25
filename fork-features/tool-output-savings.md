### tool-output-savings · Report how much tool output a run kept out of the model context

- **Status:** delivered
- **Verdict:** public
- **PR:** #126
- **Gap:** `tool-output-spool` and the entries built on it cut tool results, but nothing shows whether a run saved text or read most of it back.
- **Reproduce:** Without this change, `TestToolOutputCountsWhatARunSaved` gets zero counts and the daemon log has no "task tool output savings" line.
- **Scope:** At the end of a run the daemon logs the results cut, characters removed, characters read back, the difference, and how many cut calls had the same input as an earlier cut call. It is a log line and not a usage row, because usage is stored per model and a run's counts have no place there without a migration. Calls to managed MCP servers are not checked for repeats. An event that a sandbox does not let the reader write is not counted.
- **Retire when:** Upstream reports the size of tool results per run.
- **Rollback:** Revert the PR. Nothing reads the counts.
