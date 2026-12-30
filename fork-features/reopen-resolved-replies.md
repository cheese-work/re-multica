### reopen-resolved-replies · Reopen the whole discussion on reply

- **Status:** delivered
- **Verdict:** public
- **PR:** #668
- **Gap:** A resolution on a reply hides later replies in folded reads.
- **Reproduce:** Resolve one reply, reply to its sibling and list comments with fold=true. The new reply is missing.
- **Retire when:** Upstream reopens a discussion on any new reply whether the root or a descendant holds the resolution.
- **Rollback:** Revert this change. Previously reopened discussions remain open.
- **Upstream checked:** d2793d3234cf9e20623c8e204f78a5689139cdd3 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/3804; lacks: reopening across sibling replies.
