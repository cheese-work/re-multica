### confirmed-answers · Keep a member's answer for the file it was about

- **Status:** delivered
- **Verdict:** public
- **PR:** https://github.com/cheese-work/re-multica/pull/214
- **Gap:** A person's answer to an agent question reaches only the run it starts. A later run that works on the same file does not get it, and may ask again or guess.
- **Reproduce:** Answer an agent question about a file, then assign an agent another issue that names that file. Its prompt does not carry the answer.
- **Scope:** A question may name one repository file (`question ask --scope-file`). A member's answer is kept with that file's blob; an agent cannot confirm. `question revoke` withdraws it. Runs get it only while the repository is attached and the blob on the default branch is unchanged.
- **Retire when:** Upstream keeps person-confirmed answers per file and drops them when the file changes.
- **Rollback:** Revert the change; the `confirmed_answer` table can then be dropped with its down migration.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: confirmed answers, question memory, blob sha); lacks: any per-file store of answers
