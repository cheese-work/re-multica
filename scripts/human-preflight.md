# Human preflight experiment

Run `python3 scripts/human-preflight.py <issue>` on the work machine with Python 3,
Git and authenticated `MULTICA_CLI_PATH`. No dispatch hook is installed.
The report bundles parent and immediate-child observations, responsible roles,
waiting steps and partial coverage. It never posts a card or changes state.

Checks read blockers, repository resources, Git refs, classic GitHub token scopes,
online reviewer runtimes and reported quota. App-token false permissions remain
unknown. Git/SSH authentication denials are missing; 404, 502 and timeouts are
unknown. Login success does not establish operation permission. Unreported quota
stays unknown, even for an online runtime.

Optional exact author declarations provide explicit inventory and policy:

```
Human needed: none
Preflight host: user@host
Preflight secret: ENVIRONMENT_VARIABLE_NAME
Preflight workflows: yes
Preflight merge: approval-required
```

Human needed supports none, device, sign-in, product choice, design. Merge supports
approval-required, approved, no-deploy. The latter is an author policy declaration,
not independent evidence of authority. Missing/conflicting policy stays unknown.
Secret checks inspect local environment presence only. Host checks run SSH `true`
in batch mode with strict host-key checking; no host installation or permission
change occurs. Explicit `ssh user@host` references are also probed. Host aliases
must already be configured. Nothing guesses aliases or reads a secret value.

All v2 reads share a pool of three. A nine-second global probe deadline and
two-second command budget bound the report; expired/unavailable probes are unknown.
Exit zero means a report, not clearance. Missing Human needed is a reporting gap,
never an access detection. Tests run through `node --test scripts/human-preflight.test.mjs`.

Historical first-run effectiveness remains unproved. Keep bundled cards off.
Remove these standalone files to revert; there are no persistent effects.
