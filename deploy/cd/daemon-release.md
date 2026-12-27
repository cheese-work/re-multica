# Signed daemon channel publication

The deploy verification job publishes the backend it actually read back, including
an automatic rollback predecessor. Publication failure marks verification red;
it does not initiate another cutover or modify an installed daemon.
The deploy host needs Node 22, GNU tar, flock and Podman.

## Private host setup

To enable publication, an administrator provisions all four values in the existing
private host config. With all four absent, the workflow skips with a notice;
a partial configuration fails. Keep actual paths and tailnet names
in private operations records, outside the repository.

- `RELEASE_ROOT`: dedicated static directory containing only policy and archives.
- `RELEASE_STATE`: persistent private directory outside that root (mode 0700).
- `RELEASE_KEY`: Ed25519 PKCS#8 PEM file, owner-only (0600), outside that root.
- `RELEASE_ORIGIN`: exact `https://<machine>.<tailnet>.ts.net[:port]`, no path.

Generate the key on the deploy host with
`umask 077; openssl genpkey -algorithm ED25519 -out <private-key-path>`.
Never put it in CI secrets, workflow variables, logs, images or source control.
Restrict the deploy runner to trusted main workflows and the release administrator;
any process with the runner user can read its key. Only public key and generation
are logged. Do not enable shell tracing around private setup.

Serve only RELEASE_ROOT through **Tailscale Serve**, with HTTPS and tailnet ACLs
allowing the participating hosts. Do not enable Funnel or any public listener.
No HTTP token is required. Check from an allowed tailnet host that policy and
archive GET succeed without credentials; from outside the tailnet, check that
neither is reachable. A .ts.net URL alone cannot establish network privacy.
This change configures neither host networking nor helper activation.

## Helper configuration receipt

After the first authorized publication, record the printed `public_key` (base64
raw 32-byte Ed25519), `policy_url=RELEASE_ORIGIN/policy.json`,
`artifact_origin=RELEASE_ORIGIN`, and `channel=stable` for each participating
Linux amd64 helper. Use the helper JSON field `public_key` for the printed key.
These values must come from the actual host, never an example key.
Keep the helper disabled until its separate activation gate passes.

## Failure, rollback and rotation

Policies expire after 24 hours. Scheduled runs also renew the served policy when
less than twelve hours remain, even when no image changes. Authentic current
policies are left alone; unchanged runs do not copy or archive the binary.
If scheduling stops, an administrator republishes the verified served baseline with
`node scripts/daemon-release.mjs <host-config> <served-full-sha>` before expiry.
The command locks persistent state. Archive bytes are synced before the signed
policy is atomically replaced. An interrupted attempt may burn a generation;
retrying is safe. Never reset or restore the counter backwards, including during
server rollback or key rotation. Preserve state and key separately from CD marker
backups. Successful publication removes regular publisher archives older than 48 hours;
that exceeds policy expiry plus in-flight staging. Other files are left alone.

A server rollback publishes its older version at a newer generation. Hosts that
already upgraded stay on the newer daemon: the verifier refuses downgrades.
A compatible forward release is required to move them again. Quarantine survives;
publication cannot authorize a quarantined binary. An excluded server range stops
updates pending an explicitly compatible forward release.

Rotation: freeze helper updates, generate a new private key on the publisher host,
distribute its public key out of band to every disabled helper, switch RELEASE_KEY,
republish at the next generation, verify policy and archive staging, then unfreeze
under the activation procedure. Helpers trust one key at a time; there is no overlap
window. Retire the old key only after all hosts acknowledge.
