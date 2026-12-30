### resolve-agent-threads-on-done · Resolve agent-only discussions on completion

- **Status:** delivered
- **Verdict:** public
- **PR:** #624
- **Gap:** Completing an issue leaves its settled agent discussions unresolved.
- **Reproduce:** Create two agent-only discussions and move the issue to Done. The older discussion keeps its unresolved state.
- **Retire when:** Upstream resolves agent-only threads on completion and keeps human discussions, open questions, and the final result visible.
- **Rollback:** Revert the code and apply the down migration as a forward cleanup if already deployed. Existing resolutions remain available to reopen.
- **Upstream checked:** 3009ae3b98dad7ff03bd28091f0e7b80029b1476 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/3804; lacks: automatic resolution of eligible threads on the Done transition.
