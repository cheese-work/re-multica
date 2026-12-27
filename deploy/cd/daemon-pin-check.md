# Post-deploy daemon pin observation

`daemon-pin` is a separate job after successful server verification. A red check
never rolls back the server or gates its deployment record. It reads only:
server health, the deployed container's mirror manifest and Linux archive digest,
and `multica runtime list`. It does not contact or update host services.

The private `CD_DEPLOY_HOST_CONFIG` file also needs these keys (no quoting):

```text
DAEMON_CHECK_CLI=/absolute/path/to/multica
DAEMON_CHECK_PROFILE=observer
DAEMON_CHECK_HOSTS=[{"name":"worker-a","daemonID":"registered-daemon-uuid"},{"name":"worker-b","daemonID":"registered-daemon-uuid"}]
```

The CLI profile must already authenticate to the deployed workspace and see every
rollout daemon. Populate the inventory with every Linux rollout host, including
offline hosts; macOS/launchd is excluded. Names and daemon IDs are configuration,
not discovery: an absent host cannot disappear from the check. Missing config,
access or inventory is red. Profile tokens stay in the CLI credential store;
commands never print subprocess output, config bytes or exception details.
This PR does not provision profiles, change hosts or activate update helpers.

A hosted grace job waits 1800 seconds (30 minutes) for idle-only updates before
the read-only sample reports every host and installed/pinned versions. The wait
does not occupy the self-hosted deploy runner. Busy hosts still behind at expiry turn red; nothing is drained or killed.
Offline, missing and stale (>3 minute heartbeat) runtimes are explicitly unverified.
A missing/wrong manifest or missing/corrupt Linux archive is red at the sample.
A server replacement during the grace window is red as a stale observation.

A different daemon version passes only when the fetched Git history has exactly
one commit with that qualification version stamp and that commit contains the
server pin. Unknown or ambiguous builds stay unverified. The checkout fetches
all history; a version that has no ref in this repository needs investigation,
not a timestamp-only comparison. Re-run the failed job after resolving the lag.
Disable the observer by removing only the `daemon-pin` job; deployment and rollback
remain independent. No native app build or host update is part of this check.
