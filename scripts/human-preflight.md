# Human preflight experiment

Run `python3 scripts/human-preflight.py <issue>` on the work machine with Python 3,
Git and authenticated `MULTICA_CLI_PATH`. The default remains report-only; the opt-in trial caller is described below.
The report bundles parent and immediate-child observations, responsible roles,
waiting steps and partial coverage. It never posts a card or changes state.

Checks read blockers, repository resources, Git refs, classic GitHub token scopes,
online reviewer runtimes (capacity is unsupported and stays unknown). App-token false permissions remain
unknown. Explicit Git/SSH authentication denials are missing; credential-helper failures stay unknown; 404, 502 and timeouts are
unknown. Login success does not establish operation permission. Quota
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

## Seven-day silent trial

The daemon can call an operator-installed copy of both Python scripts before
starting a provider turn, using the task's credentials. Nothing is sent to the model,
posted as a comment or card, or used to refuse work. Enable only after review and
the normal runtime rollout approval; merging this code does not start a trial.

Daemon environment (operator configuration, never issue text or custom_env):

- MULTICA_PREFLIGHT_SCRIPT: absolute installed path to preflight-trial.py
- MULTICA_PREFLIGHT_PROJECT: target project UUID
- MULTICA_PREFLIGHT_START and MULTICA_PREFLIGHT_UNTIL: RFC3339 timestamps,
  exactly seven days apart

Python 3 must be installed on that runtime. The call is bounded to 20 seconds and
failure only logs a generic warning. Trial scope is one issue, not its family:
only issues created during the window qualify, and only their earliest started
task may record. The caller runs after the server marks the task started but
before the provider receives the task turn; it does not claim a pre-dispatch observation.
A previous started task, including a failed one, excludes retrospective capture.
Retries preserve preflight_trial_v1. Reports include the task ID, observation and
completion times and exact window; unknowns remain unknown. Metadata is written
once, after collection, by the CLI. A failed metadata write is not a recorded
observation. An operator checks daemon warnings and reconciles newly started
issues against recorded metadata to report missed coverage.

At the end, export metadata with the CLI and audit each checked issue's subsequent
question cards and access failures. Audit outcomes independently of predictions;
include negative outcomes and exclude access unrelated to the captured runtime.
Do not infer access from missing declarations, blockers or release approvals.
Use one (issue UUID, access check) pair as the counting unit. Checks group multiple
resources, so these rates are check-level, not individual credential-level.

Create an audit JSON with start, end, audit_complete (boolean), predictions and labels arrays. Each prediction has
issue, check and status from the stored report (include all statuses so the checked
issue count includes reports without alarms). Each label has issue, check, needed
(boolean) and evidence (card/failure ID, or the reviewed history for negatives).
Allowed access checks: repository_read, github_permissions, hosts_secrets.
Run python3 scripts/preflight-trial.py score audit.json. Unknown is not an alarm;
unreviewed alarms and fewer than ten real needs leave the result open. Do not
label an audit complete until every checked issue and subsequent failure is read.
False-alarm rate is false alarms / all missing access predictions; recall is found
needs / audited real needs. After seven days, pass needs recall >=50% and false
alarms <=20%. Pass permits a recommendation, never automatic activation of cards.
A miss means disable and remove the experiment. Insufficient sample stays open.

Rollback: unset MULTICA_PREFLIGHT_SCRIPT. The end timestamp also disables calls.
Stored metadata remains available for audit. Keep the issue open through the
seven-day result and independent acceptance; schedule its end review only after
the first live observation is verified, not from the merge timestamp.
