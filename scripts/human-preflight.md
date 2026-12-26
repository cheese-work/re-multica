# Human preflight experiment

Run `python3 scripts/human-preflight.py <issue>` on the work machine. Python 3,
Git and the authenticated `MULTICA_CLI_PATH` are required. Both agent workflows
can call the same command. Nothing invokes it automatically.

The output bundles observations for a parent and its immediate children, names
the responsible role and the waiting step, and reports partial coverage.
Missing declarations are reporting gaps, not evidence of an access problem.
Independent work may start; this script never grants permission or blocks work.

This is an incomplete report-only prototype: blockers, attached repositories,
read access and the author's exact `Human needed:` declaration are checked.
GitHub write rights, hosts/secrets, quota/reviewer availability and merge effects
remain `unknown`. A successful clone does not establish write permission;
a successful SSH login does not establish permission for a particular command.
No permission, secret-value, model or remote write probe is performed.

Only supported GitHub HTTPS resources are read. CLI requests run at most three
at once, within a nine-second overall probe budget and two-second per-command
budget. Failed reads or transient failures remain unknown. Exit zero means the
report was emitted, not that all requirements are met.

Tests: `python3 scripts/human-preflight.test.py` or
`node --test scripts/human-preflight.test.mjs`.

Historical evaluation did not establish the required access recall or false
alarm rate. Do not wire this prototype into dispatch or enable bundled cards.
Revert these files to remove the experiment; there are no persistent effects.
