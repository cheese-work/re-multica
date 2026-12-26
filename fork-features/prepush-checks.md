### prepush-checks · One command that runs the database-free CI checks for changed files before a push

- **Status:** delivered
- **Verdict:** public
- **PR:** #103
- **Gap:** Upstream has per-tool commands and a full `make check` that needs a database and browsers. Nothing local selects checks by changed file, so a compile error in a test, or a broken test that scans the source tree, first shows up in CI minutes after the push.
- **Reproduce:** At the pin, add a test that sends `ALTER TABLE` through a raw `Exec`. No local command short of the Go suite reports it. With the patch, `make prepush` fails on `ddl_guard_test.go`.
- **Scope:** `scripts/prepush.mjs` reuses the CI path filters and check list. The Git hook is opt-in. The two source scans in `workspace_write_fence_test.go` moved unchanged to `workspace_write_fence_scan_test.go` so they run without a database.
- **Retire when:** Upstream ships a local command that runs the tree-scanning tests and `go vet` for changed files without a database.
- **Rollback:** Revert the PR and delete the `pre-push` hook where it was installed. No runtime path changes.
