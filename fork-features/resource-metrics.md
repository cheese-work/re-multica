### resource-metrics · Report daemon host load, folder sizes and table sizes as metrics

- **Status:** delivered
- **Verdict:** public
- **PR:** #100
- **Gap:** The metrics listener covers requests, tasks and the database pool. It does not show how loaded a daemon's host is, how large the daemon's folders grow, or which tables take the space, so an operator sees a full disk only after runs fail.
- **Reproduce:** At the pin, `/metrics` has no `multica_daemon_host_*` or `multica_db_table_*` series, and `server/internal/daemon/resources_test.go` and `server/internal/metrics/daemon_resources_test.go` fail without the patch.
- **Scope:** With `MULTICA_RESOURCE_METRICS=true`, off by default, a daemon samples host CPU, load, memory, swap and free disk every minute and its own folder sizes every six hours, and sends the sample with a heartbeat. The server keeps the latest sample in memory and labels it with the daemon ID; an ID that is not a UUID is not shown. No path or file name is sent. CPU, load, memory and swap are Linux only. The server also reports size and row counts of its 20 largest tables, read at most every five minutes, whenever its metrics listener is on.
- **Retire when:** Upstream exports host, folder and table size metrics for daemons and the server.
- **Rollback:** Unset `MULTICA_RESOURCE_METRICS` to stop daemon samples, then revert the PR. No schema change.
