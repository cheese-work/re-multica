### pilot-runtime-pin · Reserve pilot runtimes and pin approved issue runs from enqueue to start

- **Status:** delivered
- **Verdict:** public
- **PR:** #473
- **Gap:** Shared runtime routing and claim recovery do not bind an issue run to one approved runtime or reserve that runtime for pilot work.
- **Reproduce:** Run `TestPilotRuntimeRouting` and `TestPilotRuntimeHTTPClaimAndStart` against a migrated test database. The fixtures verify that ordinary work stays off the reserved runtime, a pinned run claims and starts only on its approved runtime and model, recovery retains the pin, and revocation refuses claim and start.
- **Retire when:** Upstream supports issue and agent scoped runtime reservations and preserves the approved runtime and model through enqueue, claim, recovery, start, and retry, with the same routing tests passing.
- **Rollback:** Revert #473. While only test fixtures can create pins, migration 990062 can optionally be rolled back to remove the unused schema.
- **Upstream checked:** c3bce66da562a47c5bc61ddde0d567eae7d18084 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/12061; lacks: issue and agent scoped runtime reservations and an approved runtime and model carried through dispatch recovery.
