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
Remove the standalone files and unset the opt-in daemon setting to revert. Host log files remain available for audit.

## Seven-day silent trial

The daemon can call an operator-installed copy of both Python scripts before
starting a provider turn, using the task's credentials. Nothing is sent to the model,
posted as a comment or card, or used to refuse work. Enable only after review and
the normal runtime rollout approval; merging this code does not start a trial.

Daemon environment (operator configuration, never issue text or custom_env):

- MULTICA_PREFLIGHT_SCRIPT: absolute installed path to preflight-trial.py
- MULTICA_PREFLIGHT_PROJECT: target project UUID
- MULTICA_PREFLIGHT_LOG_DIR: absolute operator-only log directory outside task workdirs,
  dedicated to one project/window; directory mode 0700, records mode 0600
- MULTICA_PREFLIGHT_START and MULTICA_PREFLIGHT_UNTIL: RFC3339 timestamps,
  exactly seven days apart

Python 3 must be installed on that runtime. The call is bounded to 20 seconds and
failure only logs a generic warning. Trial scope is one issue, not its family:
only issues created during the window qualify, and only their earliest started
task may record. The caller runs after the server marks the task started but
before the provider receives the task turn; it does not claim a pre-dispatch observation.
A previous started task, including a failed one, excludes retrospective capture.
The Python command returns one observation only to the daemon. It never writes
issue metadata. The daemon stores one immutable PROJECT_ISSUE.json file, skips
recorded issues on retry and publishes only a complete valid result. Temporary
files are ignored by the scorer after interrupted writes. Reports include task,
host, agent, observation/completion times and exact window. A failed recording is
not a recorded observation; the operator reconciles starts against log files.

The daemon never injects its log path into the task environment or provider
messages. Existing provider environment filtering strips inherited MULTICA_*
configuration. These files avoid exposing predictions through issue get, but a
same-UID agent with unrestricted host access is not isolated by 0700 permissions.
Keep log access operator-only and record any exposure in the audit. Hard access
isolation needs a separate service account or a sandbox that denies host logs.

At the end, the operator copies the complete .json records from participating
hosts into one audit directory. Use one fixed window on all hosts. Do not rename
or replace duplicate issue records silently: the scorer rejects duplicate issues
and mixed windows. Audit subsequent question cards and access failures without
reading predictions first; include negative outcomes and access needs on started
issues whose observation failed. Exclude access unrelated to the captured runtime.
Do not infer access from missing declarations, blockers or release approvals.
Use one (issue UUID, access check) pair as the counting unit. Checks group multiple
resources, so these rates are check-level, not individual credential-level.

Create an audit JSON with start, end, audit_complete (boolean) and labels. Each
label has issue, check, needed (boolean) and evidence (card/failure ID, or reviewed
history for negatives). Allowed checks: repository_read, github_permissions,
hosts_secrets. Predictions are read only from the host log, never an audit-supplied
predictions array. Run:

    python3 scripts/preflight-trial.py score LOG_DIRECTORY audit.json

Unknown is not an alarm;
unreviewed alarms and fewer than ten real needs leave the result open. Do not
label an audit complete until every checked issue and subsequent failure is read.
False-alarm rate is false alarms / all missing access predictions; recall is found
needs / audited real needs. After seven days, pass needs recall >=50% and false
alarms <=20%. Pass permits a recommendation, never automatic activation of cards.
A miss means disable and remove the experiment. Insufficient sample stays open.

Rollback: unset MULTICA_PREFLIGHT_SCRIPT. The end timestamp also disables calls.
Stored host log files remain available for audit. Keep the issue open through the
seven-day result and independent acceptance; schedule its end review only after
the first live observation is verified, not from the merge timestamp.
