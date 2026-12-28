### daemon-release-channel · Stage only signed, approved daemon releases without installing them

- **Status:** delivered
- **Verdict:** public
- **PR:** #216
- **Related PRs:** #306. Publish the signed policy and archive for the served build.
- **Gap:** Upstream self-update follows the latest GitHub release (`cli.FetchLatestRelease`) or a binary replaced on disk. An installation cannot restrict itself to a release its administrator approved. Nothing reads a signed, expiring approval with replay protection, and no fetch path stages a verified binary while leaving the live executable untouched.
- **Reproduce:** At the pin, `server/internal/daemon/releasechannel` does not exist. `go test ./internal/daemon/releasechannel` covers the policy checks, staging and quarantine.
- **Scope:** `server/internal/daemon/releasechannel` only. A staging lock runs one `Stage` at a time; a separate state lock, shared with `Recheck` and `Quarantine`, is held only around state reads and writes. `Stage` checks quarantine and generation again before it returns and then removes older staged and partly written files, the generation of every authentic newer policy is saved even when it is refused, and `Recheck` confirms that a staged release is still approved. Its caller is `multica daemon update-helper`, which treats `ErrNoUpdate` (a sound policy whose version is already installed or excluded by the pin) as nothing to do.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: signed release policy daemon update; daemon update signature verification ed25519; staged daemon release channel quarantine); lacks: a signed, expiring release approval with replay protection, and staging that leaves the live binary alone
- **Retire when:** Upstream verifies a signed, expiring release policy with generation replay protection, pins and quarantine, and stages the approved binary without installing it, so the same tests pass against upstream code.
- **Rollback:** Revert the PR. Delete any `channel-state.json` and `*.staged` files an administrator created in the private state directory.
