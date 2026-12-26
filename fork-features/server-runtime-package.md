### server-runtime-package · Packaged Linux server setup

- **Status:** delivered
- **Verdict:** public
- **PR:** #265
- **Gap:** Add a machine only installs the CLI. A sandboxed Linux runtime package needs separate authenticated deployment data and a checksum-verified install command.
- **Reproduce:** Open Add a machine on upstream; Computer has CLI setup but no packaged server path or runtime-package descriptor.
- **Retire when:** Upstream provides authenticated package discovery, checksum-gated installation and a responsive server setup path with recovery guidance.
- **Rollback:** Revert #265 and unset MULTICA_SERVER_PACKAGE; existing Computer setup continues to work.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/11906; lacks: packaged sandboxed Linux runtime setup (also checked [#10622](https://github.com/multica-ai/multica/pull/10622)).
