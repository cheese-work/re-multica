### inbox-question-preview · Read the question in its inbox row

- **Status:** delivered
- **Verdict:** public
- **PR:** RC-938
- **Gap:** Agent question notifications fall through to a generic label, hiding the question despite structured question content being available.
- **Reproduce:** Post an agent question, then inspect its inbox row: it only says Waiting for your answer.
- **Retire when:** Upstream shows the first question, optional recommendation and additional-question count in the existing row.
- **Rollback:** Revert this change; extra details are optional and older clients ignore them. No backfill.
- **Upstream checked:** 0ab6397e7bcb02bd20421d05b39d40a2ce02a88d 2026-12-28; nearest: none (searched: open PRs question inbox; open issues question preview); lacks: agent_question detail-label case and question preview fields.
