### resume-tool-output · Keep saved tool outputs for the next run of an agent session

- **Status:** delivered
- **Verdict:** public
- **PR:** #122
- **Gap:** `tool-output-spool` saves outputs in the task's temporary directory. A run that resumes the session still has the handles in its context, but the files are gone.
- **Reproduce:** With `tool-output-spool` only, the "resumed" case of `TestRunTaskAntigravityBoundsManagedMCPResults` fails: the next run starts with an empty directory.
- **Scope:** Outputs are kept under the workspaces root, in one directory per workspace, agent, provider and session. A run gets only its own session's directory. When the runtime starts a new session instead of resuming, the new outputs go with the new session. Garbage collection deletes outputs older than 7 days, then the oldest above 1 GiB in total. Files stay redacted with mode 0600.
- **Retire when:** Upstream keeps bounded tool results for as long as a session can be resumed.
- **Rollback:** Revert the PR and delete `.tool-output` under the workspaces root. Nothing else reads it.
