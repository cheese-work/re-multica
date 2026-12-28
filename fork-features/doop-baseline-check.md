### doop-baseline-check · Flag a deployment whose UI changes the design baseline does not show

- **Status:** delivered
- **Verdict:** public
- **PR:** #132
- **Gap:** A design canvas that records what runs today goes stale after a deploy unless something compares it with the deployed commit.
- **Reproduce:** At the pin, no workflow records or compares a design baseline. `node --test scripts/doop-baseline.test.mjs` fails.
- **Scope:** `.github/workflows/cd-deploy.yml` (`baseline` job) and `scripts/doop-baseline.mjs`. The job runs only after a verified cutover, reads the recorded commit from the `doop-baseline` branch and fails when web UI paths differ. It changes nothing on the host.
- **Retire when:** Upstream ships an equivalent, or the project stops keeping a design baseline.
- **Rollback:** Delete the job, the script and its test.
