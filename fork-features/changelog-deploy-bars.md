### changelog-deploy-bars · /changelog shows what each deploy of this server brought

- **Status:** delivered
- **Verdict:** public
- **PR:** #158
- **Gap:** the changelog groups this server's changes by merge day, so a reader cannot tell what runs now, what ran before, or how many changes shipped without a note; the build stamp showed a cut release name instead of the commit and its date.
- **Reproduce:** open `/changelog` of a self-hosted server after two deploys without the patch.
- **Retire when:** upstream's changelog lists the deploys of the server that serves it.
- **Rollback:** revert the PR.
