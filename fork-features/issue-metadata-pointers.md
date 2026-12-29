### issue-metadata-pointers · Bound issue metadata reads and validate pointer writes

- **Status:** delivered
- **Verdict:** public
- **PR:** #491
- **Gap:** General-purpose issue metadata can crowd MCP issue reads, and workspace operators cannot restrict incoming metadata to compact delivery pointers.
- **Reproduce:** Read an issue with more than 2 KiB of legacy metadata through MCP `get_issue`. It inlines the full bag. Try writing an unknown key while testing strict pointer validation. The legacy write path accepts it.
- **Scope:** MCP omits oversized metadata and exposes full readback with `content_of: metadata`. The default-off `issue_metadata_pointers` workspace flag validates the resulting bag atomically.
- **Retire when:** Upstream bounds inline issue metadata with explicit recovery and supports equivalent opt-in, atomic pointer and size validation. Replay the read, write and workspace-isolation tests against upstream.
- **Rollback:** Disable the pointer flag to restore legacy writes. Revert the PR to restore the prior MCP read payload. Neither step rewrites metadata.
- **Upstream checked:** d4160da3465dedbbec3171ad9bb1868b0ce3a406 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/8158; lacks: bounded MCP metadata with explicit readback and a workspace pointer allowlist.
