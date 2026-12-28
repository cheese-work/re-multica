### daemon-mirror-in-image · The server image carries its own daemon builds

- **Status:** delivered
- **Verdict:** public
- **PR:** #146
- **Gap:** the daemon release mirror had to be filled and configured by hand, so deployed servers answered 503 and daemons stayed on old builds; `multica update` on a fork build still downloaded the upstream release.
- **Reproduce:** request `/api/runtimes/mirror` on a deployed server without the patch, or run `multica update` with a stamped build.
- **Retire when:** upstream ships daemon builds from the connected server.
- **Rollback:** revert the PR.
