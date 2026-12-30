# Fork feature entries

One file per fork change, so that two PRs can each add one without a conflict.
The rules and the older rows are in [FORK-FEATURES.md](../FORK-FEATURES.md).

Name the file after the change, in lower-case words joined by `-`, and use that
name in the heading. `workspace-export.md` looks like this:

```markdown
### workspace-export · Export a workspace with one command

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** why upstream falls short
- **Reproduce:** how to see the gap without the patch
- **Retire when:** what upstream must ship
- **Rollback:** how to undo the patch
- **Upstream checked:** <40-char upstream main sha> <YYYY-MM-DD>; nearest: <link | none (searched: terms)>; lacks: <what it does not do>
```

`Status`, `Verdict` and `PR` take the same values as the table columns. Check
with `node scripts/check-fork-features.mjs --base origin/main --upstream upstream/main`.

Before writing code, search upstream `main`, its open pull requests and issues.
`Upstream checked` records that search. Every entry a pull request adds or
changes needs it; older entries do not, and a change to only `Status` and `PR`
does not count.

With `--base`, the check also fails a changed entry that stays `planned` when the
commit that added it already carried its code. Set it to `delivered` and cite the
PR. With `--upstream upstream/main`, a new production folder that upstream does
not have fails unless an entry names its path.

The `fork-size` CI job also requires a `feat` pull request that
changes product code to add or edit a ledger entry. If an existing entry already
explains the feature, add `Fork-Feature: <entry-id>` on its own line in the PR
description. Use the filename without `.md` or a legacy row ID such as `S23`.

When reusing an unchanged feature entry, also add this standalone line to the PR
description so the author preflight can verify the upstream search:

```text
Upstream checked: <40-char upstream main sha> <YYYY-MM-DD>; nearest: <link | none (searched: terms)>; lacks: <remaining gap>
```

Replay the checks with `PR_TITLE` and `PR_BODY` set to the planned PR text.
