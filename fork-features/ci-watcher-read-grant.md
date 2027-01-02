### ci-watcher-read-grant · Give a scheduled CI watcher read access to a GitHub App installation

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The daemon repository token route requires a running task. A scheduled service lacks a token for reading private Actions jobs, check annotations, and pull requests.
- **Reproduce:** Run the scheduled watcher with no GitHub login and a workspace that has a linked GitHub App. The watcher cannot read jobs in the private repositories.
- **Scope:** The `ci-watch` purpose on the daemon repository token route uses a configured user and installation owner, verifies an exact read grant, and defaults to off. The watcher mints and revokes the grant per scan.
- **Retire when:** Upstream provides a configured, read-only installation grant for a scheduled service outside agent tasks.
- **Rollback:** Disable the watcher timer and remove the two CI watcher settings from the backend environment.
- **Upstream checked:** 59a513582593965b7c574d431d5139f2d41ab42e 2027-01-02; nearest: https://github.com/multica-ai/multica/issues/9279; lacks: a read-only installation grant for a scheduled watcher.
