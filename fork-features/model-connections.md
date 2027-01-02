### model-connections · Workspace model connections for Claude runs

- **Status:** delivered
- **Verdict:** public
- **PR:** #454
- **Approved design:** [RC-422 Settings v1.0](https://github.com/cheese-work/re-multica/blob/main/design/rc-422/approved/settings-navigation.md) adds Model connections before Shared MCP tools. After #781 restored Integrations, Shared MCP tools is one row below upstream.
- **Gap:** A Claude daemon needs credentials on its machine or separate connection settings for each agent.
- **Reproduce:** Open workspace Settings on the upstream pin. An owner cannot pick a default model connection and run a Claude agent through a task-scoped inference lease.
- **Scope:** `server/internal/modelconnection` provides one workspace default on an enrolled Claude runtime. The server seals the inference key, checks the run claim on every request, and reserves the configured upper charge before dispatch. Host credentials remain available when the connection is disabled.
- **Configuration:** `MULTICA_MODEL_CONNECTION_UPSTREAM` pins the HTTPS Sub2API inference base. `MULTICA_MODEL_CONNECTION_PROFILE=sonnet-opus-5-6-200k-standard-single-dispatch` requires a verified Sonnet 5.6 and Opus 5.6 routes that enforce at most 200,000 priced input tokens per request (including cache reads and writes) with standard pricing, no more than one billable dispatch per request and a matching group credential. Verify both routes before configuring this profile. The previous profile leaves the connection unavailable. Upgrade the selected machine’s daemon before using the new profile. `MULTICA_MODEL_CONNECTION_KEYS_FILE` accepts a private JSON file mapping positive key versions to base64-encoded 32-byte keys. Existing KMS keys are used when the file is absent. Retain earlier versions while their ciphertext is in use.
- **Retire when:** Upstream delivers workspace-owned model credentials, per-run inference authorization and source attribution independently of host auth.
- **Rollback:** Disable the workspace default to revoke leases. Retain the key versions and database rows for re-enabling the connection.
- **Upstream checked:** 2ac40dedd1b38171d857e16b6c701e9abf2e2ff6 2026-12-28; nearest: https://github.com/multica-ai/multica/issues/13297; lacks: a server-held workspace credential with an attempt-specific inference lease.
