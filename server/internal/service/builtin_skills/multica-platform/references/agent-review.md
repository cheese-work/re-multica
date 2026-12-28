## Recording an agent review PASS

When the default-off agent-review feature is enabled, a reviewer who has finished
reviewing a linked PR must record the PASS from that active issue run using its task token:

    multica issue pull-requests record-pass <issue> <mirrored-pr-uuid> --head-sha <full-head> --base-sha <full-base>

Read the mirrored PR UUID with `issue pull-requests <issue> --output json`.
Repeat `--label <name>` for every reviewed label (omit only for an empty set).
An exact-head PASS comment alone does not record the required check.
For a permitted same-lab exception, add `--same-lab-clean-session-reason <reason>`;
the server requires the daemon's execution receipt to confirm no session was resumed.
Missing receipts are refused; the enqueue flag cannot establish a clean session.
Check the returned `state` and `posted`: a stored PASS may still be pending or fail
the provenance/hold gates, and a failed status write is retried separately.
