### doc-reorder · Set sibling order from the CLI

- **Status:** delivered
- **Verdict:** public
- **PR:** #674
- **Gap:** The tree API can reorder documents and folders, but the CLI cannot set positions or protect against a concurrent move.
- **Reproduce:** Run `multica doc --help` and look for a command to place one folder before another without renaming them.
- **Retire when:** Upstream offers sibling-only ordering for documents and folders and lists each subtree in that order.
- **Rollback:** Restore the previous order by supplying the saved sibling IDs, then revert #674. No schema changes.
- **Upstream checked:** f49c6daa93f158e65c60e33bbc78bda13a92be9d 2026-12-31; nearest: https://github.com/multica-ai/multica/blob/f49c6daa93f158e65c60e33bbc78bda13a92be9d/server/internal/handler/doc.go#L1396; lacks: CLI reorder and a sibling-only precondition.
