### google-analytics-setup · Set up Google Analytics Viewer access

- **Status:** delivered
- **Verdict:** public
- **PR:** #852
- **Gap:** The Apps directory lacks a Google Analytics setup page and the Members tab cannot manage per-member team app access.
- **Reproduce:** In Apps, open Google Analytics, copy the service account email and check Viewer access. As the workspace owner, open a member’s action menu and approve a grant or removal with a passkey.
- **Retire when:** Upstream offers Google Analytics Viewer discovery with scoped per-member connection access and passkey confirmation.
- **Rollback:** Revert the UI and API projection changes. Stored team app grants remain usable by the server.
- **Upstream checked:** bf3e2d73c27cb4c2454e52c4d43ff16f57955cd9 2027-01-02; nearest: https://github.com/multica-ai/multica/pull/11661; lacks: per-member team app access and GA4 Viewer setup.
