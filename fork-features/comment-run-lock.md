### comment-run-lock · Lock comments after their run finishes

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** A run's original input and output can be edited or removed after completion.
- **Reproduce:** With the workspace lock enabled, edit or delete an issue comment tied to a completed, failed, or cancelled run. The server refuses the write and the web comment menu explains why. An unrelated comment remains editable.
- **Scope:** Issue comment content, including attachments and Secret Scan redaction. The workspace setting defaults off. Whole issue and workspace teardown still apply.
- **Retire when:** Upstream ships an equivalent workspace toggle and refuses the same mutations.
- **Rollback:** Turn the setting off through workspace configuration approval. Reverting the code removes enforcement. Dropping the provenance column removes posting-run history preserved across edits.
- **Upstream checked:** 1aa1a63129240b32aa340ee6e5eee43488d08465 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/10616; lacks: a workspace policy that refuses writes to comments associated with finished runs.
- **Related upstream:** Thread deletion in https://github.com/multica-ai/multica/pull/9219 changes the same mutation surface.
