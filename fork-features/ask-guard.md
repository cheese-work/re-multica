### ask-guard · Let a workspace stop agents from tagging people for nothing

- **Status:** delivered
- **Verdict:** public
- **PR:** #151
- **Gap:** Every member mention in an agent comment reaches that person's inbox as a request for attention, also when there is nothing to answer, such as asking someone to merge work the agent may merge itself, or a status report. Real questions then sit among them.
- **Reproduce:** As an agent run, comment `[@Name](mention://member/<user-id>) please merge the pull request.` The person gets a `mentioned` notification although no question is open.
- **Scope:** Off by default. `settings.ask_guard_mode` is `off`, `warn` or `block` (`multica workspace update --ask-guard-mode`). With `block`, an ordinary agent comment does not notify the people it names (member mention or `@all`) and a question card must carry a `gate` saying what needs the person. Mentions between agents and comments by people are unchanged. No text matching: only typed fields decide. Not covered: issue descriptions and doc comments.
- **Retire when:** Upstream lets a workspace limit which agent comments notify people.
- **Rollback:** Set the mode to `off`. To remove: delete the `ask_guard` files and `util/ask_guard.go`, and restore their call sites.
