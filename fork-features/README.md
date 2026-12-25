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
with `node scripts/check-fork-features.mjs --base origin/main`.

Before writing code, search upstream `main`, its open pull requests and issues.
`Upstream checked` records that search. Every entry a pull request adds or
changes needs it; older entries do not.
