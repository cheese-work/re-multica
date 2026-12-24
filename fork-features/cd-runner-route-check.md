### cd-runner-route-check · Check the build runner label before a build is queued

- **Status:** delivered
- **Verdict:** public
- **PR:** #140
- **Gap:** The qualification build picks a runner by label and then refuses it by name. Nothing compares the two before a build is queued, so a label on an unlisted runner fails the build and a label no runner carries leaves it queued.
- **Reproduce:** At the pin, `scripts/cd-runner-route.mjs` does not exist, and `node --test scripts/cd-runner-route.test.mjs` fails without the patch.
- **Retire when:** The fork's qualification build is removed, or upstream reports an unroutable or refused build runner label before queueing a build.
- **Rollback:** Revert the PR. The command has no caller in a workflow, so no build changes.
