### isolated-cache-filter · Fetch isolated checkout refs from blobless caches

- **Status:** delivered
- **Verdict:** public
- **PR:** #258
- **Gap:** Isolated checkout ref synchronization asks a partial cache for missing blobs, causing a bad pack header error.
- **Reproduce:** Run `go test ./internal/daemon/repocache -run TestIsolatedCheckoutSyncMissingBlobs` from `server` without the fix.
- **Retire when:** Upstream supports filtered cache ref fetches without persisting path-named promisor remotes.
- **Rollback:** Revert this change; fetch directly from origin in affected existing checkouts.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: bad pack header, sync cache refs); lacks: filtered isolated cache ref synchronization.
