### daemon-update-gate · Hold claims until an updated daemon is verified

- **Status:** delivered
- **Verdict:** public
- **PR:** #198
- **Gap:** Upstream's new daemon claims work as soon as it starts, before anything has checked that it is the intended build and that the server answers it. A failed update can then strand work on a daemon about to be replaced.
- **Reproduce:** At the pin, the daemon reads no update journal and `/health` has no `update_ack`. `go test ./internal/daemon -run 'TrialDaemon|Predecessor|DrainPeerLiveness'` covers the claim hold, the acknowledgement and predecessor liveness.
- **Scope:** Opt-in through `MULTICA_DAEMON_UPDATE_JOURNAL`, which nothing sets yet. While that journal holds an uncommitted or unreadable attempt, the daemon claims nothing. A daemon started under the attempt reports the attempt ID and the SHA-256 of its running image on `/health`, only after the server answered a heartbeat for every registered runtime. A draining predecessor is judged alive by a held file lock, so a reused PID neither keeps it alive nor hides it. No update helper or supervisor adapter ships here.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/13438; lacks: a claim hold or server acknowledgement for a newly updated daemon
- **Retire when:** Upstream keeps a new daemon from claiming until the update that started it is verified.
- **Rollback:** Unset `MULTICA_DAEMON_UPDATE_JOURNAL`, or revert the PR. A ledger written with a lock is read by an older daemon by PID, as before.
