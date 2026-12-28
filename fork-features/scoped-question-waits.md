### scoped-question-waits · Keep a question scoped to its waiting step

- **Status:** delivered
- **Verdict:** public
- **PR:** #276
- **Gap:** Every question parks the entire issue; independent work needs a scoped wait.
- **Reproduce:** Ask a card with `holds_step` before this change; the issue still parks.
- **Retire when:** Upstream supports scoped question waits and repository approval checks.
- **Rollback:** Omit `holds_step` or revert.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/13157; lacks: scoped waits, standing approval checks and morning batch reporting

A question payload may set `holds_step` (up to 300 characters). The card names
that step and leaves the issue status alone. Evidence checks still apply.
Without this field, question parking and release behave as before.
Continue independent work; move to `cheese_decision` yourself only when none remains.
Closing a scoped card never changes status. On resume, check remaining gates and set status yourself.

Standing approvals live in a Workspace Doc per repository, outside this public
repository. Each non-heading line is `quote · YYYY-MM-DD · comment URL`; dates
are UTC. Read the Doc before asking. Validate it with:

```sh
node scripts/standing-approvals-check.mjs "$DOC_ID" "$OWNER_MEMBER_ID"
```

The read-only check resolves each source through the managed CLI, requires the
owner's whole native comment (outer whitespace ignored) and refuses excluded grants. Empty Docs grant nothing.
A reading rule is sufficient: the server cannot decide whether a card is covered.

```sh
node scripts/question-wait-report.mjs night "$PROJECT_ID"
node scripts/question-wait-report.mjs report "$ROLLOUT_ISO" "$PROJECT_ID"
```

The report compares adjacent seven-day windows at rollout. Idle hours exclude
the union of running intervals on each issue. Questions per finished issue use
all cards on issues that entered `done` in that window. Night wait is the median
for answered (not dismissed) cards created in the window, answered by its end;
its sample count is included. Unanswered cards are censored, not zero wait.
A missing denominator or unfinished after window gives no PASS. Truncated CLI
history fails the run. Save the baseline on the private issue, never in this repo.
After rollout, rerun with the actual rollout timestamp once seven days have elapsed.

No server notification change or deployment is included. The existing morning
brief consumes `night` output for the most recent completed 00:00–06:00 ICT window; its owner applies the paragraph in the PR body.
Rollback: omit `holds_step` for old parking behavior, or revert this change.
