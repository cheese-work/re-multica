### preview-lease-audit · Audit expired declared preview leases

- **Status:** delivered
- **Verdict:** public
- **PR:** #747
- **Gap:** Declared environments persist a PID across daemon restarts without a launch identity that an offline auditor can verify.
- **Reproduce:** Run the Linux `TestAuditPreviewLeases` fixture or pass a local environment state directory to the experimental `multica env lease-audit` command.
- **Scope:** Declared Linux previews, with read-only reporting of the verified session resident bytes and cumulative CPU seconds.
- **Retire when:** Upstream supports an offline, read-only audit of expired previews with process identity verification.
- **Rollback:** Revert the PR. The recorded identity field is optional.
- **Upstream checked:** 394e6357c370366103cc6766943c1355532644f7 2027-01-01; nearest: https://github.com/multica-ai/multica/issues/8410; lacks: a read-only audit for expired declared previews
