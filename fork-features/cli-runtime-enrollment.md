### cli-runtime-enrollment · Approve a machine through CLI authorization

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Remote CLI authorization only supports sign-in using a browser-generated login code. It has no workspace-scoped machine approval.
- **Reproduce:** Enable `MULTICA_RUNTIME_ENROLLMENT_ENABLED` and run `go test ./cmd/server -run '^TestCLIEnrollment'` against a migrated test database from `server/`.
- **Retire when:** Upstream supports workspace-scoped machine requests and explicit human approval without granting the approver's login.
- **Rollback:** Unset `MULTICA_RUNTIME_ENROLLMENT_ENABLED` and restart the server. Before downgrading the schema, clear outstanding enrollment requests and switch to the previous server version.
- **Upstream checked:** 20742fb9e6fac42348ca34be32cd607324de43d7 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/11680; lacks: workspace enrollment permission and approval without user credentials.
