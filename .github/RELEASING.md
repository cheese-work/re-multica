# Release runbook

## Normal release

Release from a reviewed commit on `main` by creating and pushing a new semantic
version tag such as `v0.18.4`. The Release workflow intentionally has no manual
trigger: a tag push is the only event that can publish binaries, Homebrew
formulae, and container images.

The verification job runs the Go tests and `govulncheck` before any publishing
job starts. The vulnerability scan is fail-closed by default.

Release notes use GoReleaser's GitHub changelog to credit commit authors and
recognized co-authors between the previous and current tags. Keep all commits,
including documentation, tests, and chores, so their authors are credited too.
Squash commits take their message from the PR description, and GitHub appends
`Co-authored-by:` trailers collected from the branch's commits under a
`---------` separator. Add co-authors to a branch commit (see
`CONTRIBUTING.md#crediting-co-authors`) rather than only in the PR description,
and do not override the merge body with `-b`/`--body` unless every
`Co-authored-by:` line is preserved at its end.
Commit-subject `@` characters are separated from the following text with an HTML
comment; only the generated author mentions populate GitHub's Contributors list.

CI and release jobs require Go `~1.27.4`: at least 1.27.4, while accepting
newer 1.27 patches. This security floor is independent of the development
minimum in `server/go.mod`. A plain `1.27.x` can resolve to an older patch
while the `setup-go` version manifest catches up with an official Go release.
When raising the security floor, update all Go workflows and the pinned
Go builder image in `Dockerfile` together so shipped binaries also receive
the fixes.

## Emergency vulnerability-scan bypass

Use the bypass only when `govulncheck` itself or its live vulnerability database
is unavailable, or when maintainers have documented a confirmed false positive
that blocks an urgent release. Never use it to publish a release with an
unresolved reachable vulnerability.

1. Record the reason and maintainer approval in the release issue or pull
   request, and confirm no other release is in progress.
2. In **Settings → Secrets and variables → Actions → Variables**, set the
   repository variable `ALLOW_VULN_BYPASS_FOR_TAG` to the exact release tag,
   for example `v0.18.4`.
3. Re-run the failed Release workflow for that tag. A different tag, an empty
   value, or any typo keeps the scan enabled.
4. Confirm the verification log contains the explicit bypass warning and retain
   the workflow URL in the incident record.
5. Delete `ALLOW_VULN_BYPASS_FOR_TAG` immediately after the release run
   completes. The tag-scoped value prevents a concurrent release with another
   tag from inheriting the bypass.

Every Go binary retains its compiler version in the standard Go build metadata;
use `go version -m <binary>` when auditing a downloaded release artifact.

## Stable release promotion

This fork ships the web client, server images and CLI/daemon; releases build and
publish no native desktop or mobile installers (RC-251).

GoReleaser publishes a public release with `make_latest: false`. CLI entry points
that read Latest keep using the previous complete version until promotion.
Homebrew continues to publish normally because CLI archives are already public;
container tags are independent. The release page and GitHub notifications can
show the new release before promotion.

`.github/workflows/promote-release.yml` is the only entry point for changing
Latest. The release workflow calls it after the `release` job has uploaded the
CLI archives. It can also be dispatched manually:

```bash
gh workflow run promote-release.yml --repo multica-ai/multica --ref main -f tag=vX.Y.Z
```

The workflow uses the reviewed validator from `main`, not executable code from the
requested tag. It serializes promotion globally and only promotes a stable
semantic version newer than the current Latest. Repeating a completed promotion
or finishing an older release after a hotfix leaves Latest unchanged. Its job is
guarded to `multica-ai/multica`, so in this fork it is skipped.

The gate requires all six CLI targets in both legacy and versioned archive names
plus `checksums.txt`, each uploaded with a non-zero size. Missing assets produce
a `waiting` result with a list of blockers and leave Latest unchanged.
API/authentication failures fail the job. Inspect the promotion run result; a
successful dispatch only means the run was queued. If needed, correct the failed
upload and dispatch the workflow again. Do not bypass the gate with a direct
`gh release edit --latest`.

For a faulty release, publish a higher patch version through the same gate.
Do not move Latest backwards. Removing `make_latest: false` reintroduces the
incomplete-release window and is not a version rollback.

## Re-Multica CLI releases

Run [Release](https://github.com/cheese-work/re-multica/actions/workflows/release.yml)
from protected `main`. The default dispatch builds and runs the CLI on the four
macOS and Linux targets and uploads Actions artifacts. Select
`publish_fork_cli` to publish those builds with `checksums.txt` as the latest
public release. The version comes from the web package version and the
commit's time in ICT, using the same format as CD qualification.

The installer and public CLI updater both use this repository's latest
release. Publish the first CLI release before merging the installer and web
command changes. Keep the latest marker on a complete CLI release. Create
other releases with `--latest=false`.
