CD's `baseline` job uses `needs.verify.outputs.served`. A stale or missing
`doop-baseline` ref leaves the job red and creates one assigned Baseline chore.
The job is independent of deployment and rollback. Creation errors are included
in the job summary; retrying reuses the chore, including previously recorded SHAs.

The job serializes writers with `doop-baseline-chore`. Keep that concurrency group
for manual replays too: listing and creating are not an atomic server operation.
Never run an independent writer concurrently with CD.

Setup: SysAdminus supplies repository variable `DOOP_BASELINE_CLI`, an absolute
path to an executable wrapper on the CD runner. The wrapper invokes the managed
Multica CLI with a dedicated automation identity and the correct workspace/server.
It must support issue list/get/create/update for the configured project and
assignment to DevPool. Do not copy a personal login or token into CI. No Doop
credential is needed by this job.

The worker updates the canvas with sample data, re-reads the chore's latest
target, verifies it is deployed, and moves the ref only after updating the page.
Re-run the baseline job after that to get a green result. An existing closed chore
for a still-stale target is reported rather than duplicated; reopen it to recover.

Replay: `node --test scripts/doop-baseline*.test.mjs`. For a serialized live replay,
use the service CLI and run `BASELINE_CREATE_CHORE=true node scripts/doop-baseline.mjs
<verified-deployed-sha> <stale-ref>`, with the GitHub run environment populated.
The first attempt creates one chore; the retry reports it without writing.
Rollback: revert this PR. Existing chores remain as normal issues.
