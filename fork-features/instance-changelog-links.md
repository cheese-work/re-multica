### instance-changelog-links · Changelog links open this server's page

- **Status:** delivered
- **Verdict:** public
- **PR:** #145
- **Gap:** every in-app changelog link opens the upstream site, which lists none of this server's changes, and the qualified web image was built without the fork's entries.
- **Reproduce:** open the help menu on a self-hosted server without the patch and follow Changelog.
- **Retire when:** upstream links the changelog of the connected server.
- **Rollback:** revert the PR.
