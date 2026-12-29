### ask-guard · Let a workspace stop agents from tagging people for nothing

- **Status:** delivered
- **Verdict:** public
- **PR:** #151
- **Upstream checked:** 7a0bbe0f2a2cd034f073a995c1e4e320633e7313 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13108; lacks: server validation of typed decision details.
- **Gap:** Every member mention in an agent comment reaches that person's inbox as a request for attention, also when there is nothing to answer, such as asking someone to merge work the agent may merge itself, or a status report. Real questions then sit among them.
- **Reproduce:** As an agent run, comment `[@Name](mention://member/<user-id>) please merge the pull request.` The person gets a `mentioned` notification although no question is open.
- **Scope:** Off by default. `settings.ask_guard_mode` is `off`, `warn` or `block` (`multica workspace update --ask-guard-mode`). With `block`, an ordinary agent comment does not notify the people it names (member mention or `@all`) and a question card must carry a `gate` saying what needs the person. Preview, design/product and permission-related gates also require structured details. Try posting a product card with option labels only to see which fields the server requires. Mentions between agents and comments by people are unchanged. No text matching: only typed fields decide. Not covered: issue descriptions and doc comments.
- **Retire when:** Upstream lets a workspace limit which agent comments notify people.
- **Rollback:** Set the mode to `off`. To remove: delete the `ask_guard` files and `util/ask_guard.go`, and restore their call sites.

### Recommendation audit

The server recomputes `question.review_candidate` during normalization: true when
any option is recommended and the card has neither `gate` nor `decision_kind`. Client-supplied values are
ignored. The observation is stored in the existing comment JSON, with its comment,
issue, author and creation time; no new database or logs containing question text.
This audit is always log-only. It does not turn on the legacy `ask_guard_mode=block`
(which continues to require a gate independently). A workspace in block mode
rejects ungated cards before they can enter this stored-card audit. Plan the
48-hour trial with that coverage limit explicit; changing a live guard setting
requires separate approval. Gates now also accept `secrets` and `unclear_request`.

After an approved deployment, record its SHA and UTC start/end (48 hours) on the rollout issue.
Read question comments in that interval through `multica issue comment list`;
expand the complete threads and review every `review_candidate=true` card by hand.
List each comment/issue link and classify right (reversible/no human decision),
wrong (access, permission, secret, spend, deploy, destructive/irreversible, client
release, design gate or unclear request), or unresolved. Do not infer correctness
from whether the owner picked the recommendation. Wrong-refusal rate is
wrong / (right + wrong); show unresolved and zero-case windows separately.
A persisted `false` is not rollout provenance: rewriting an older card also
serializes that default. Select cases by original comment creation time within
the verified deployment window, not by the presence or value of this field. Compare `cards_per_landed` with the workspace scorecard baseline and target. Ask on the rollout issue before adding enforcement; deployment starts the trial,
merging alone does not. Roll back the binary to stop new observations; existing
cards and answers remain valid.
