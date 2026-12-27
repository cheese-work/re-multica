### project-docs · Scope documents and folders to a project

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Documents have workspace and personal scopes but no project boundary.
- **Reproduce:** Create a private project, then create a non-private document; a workspace member outside that project can read the document.
- **Scope:** Additive nullable project IDs, project access through the shared project policy, inherited folder scope, API and CLI, task principals, collaboration, events, plugin reads and document-owned attachments. No UI picker in this slice.
- **Retire when:** Upstream provides equivalent project document access on all read and write paths, with compatible API and CLI behavior.
- **Rollback:** Disable new project writes; move project documents and folders to private. Retain document attachment access checks until those files are deleted or safely rehomed: an older server does not understand their owner. Do not revert attachment protection merely because document rows are private.
- **Upstream checked:** eec63d913dfb7a1232e48b514c738de6f8ec41e1 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/12025 (open, attachment lifecycle only); lacks: project visibility and project principals across document paths

Server writes are gated by the default-off `docs_project_scope` flag. Enable only after every serving replica understands the new scope. Private proxy storage is required: public object URLs and already-issued external storage signatures cannot be revoked by a document access check. Before enabling after a storage-mode change, make objects private and invalidate or expire external signed URLs. Reads of existing project rows stay protected with the flag off.

New uploads use multipart `doc_id` (CLI `attachment upload --doc <id>`) so the file has its scope before the document is saved. Uploads made without an owner retain their existing draft behavior until attached; clients implementing project editing must pass the document owner on upload. A file has one owner; references elsewhere do not grant access or transfer ownership. Historical canonical and stored-URL attachment links retain their original author's binding authority. Deleting the owner leaves any retained file inaccessible.

Replay the optional vault contract check against an explicitly supplied authorized checkout:
`python3 e2e/kg-vault-project-scope.py /path/to/authorized/kg-vault`.
It calls both existing sync entry points with synthetic transport responses; it never fetches another repository. This is a manual integration replay, not an automatic CI claim.

Upstream #9681 is closed without merge and covered project links rather than this access boundary. Open #12025 overlaps the attachment ownership portion; consolidate that portion when equivalent upstream code lands. No matching open project-document access implementation was found in the title/body searches.
