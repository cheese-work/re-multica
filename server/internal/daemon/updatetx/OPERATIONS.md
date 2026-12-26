# Daemon update helper

The helper installs a daemon release that a signed policy approves, and puts the
previous binary back when the new one does not come up. It applies to a daemon
that runs as a systemd user unit. It is off unless an administrator sets it up,
and nothing schedules it yet.

## Bootstrap

1. Put a copy of this build of `multica`, or a newer one, at a path of its own
   (`<helper>` below). The helper refuses a unit whose `ExecStartPre` runs any
   other executable, so the launch guard is never older than the helper.
2. Create the journal and state directories with mode `0700`. The state
   directory must be on the same filesystem as the daemon binary (`<live>`).
   Keep both directories outside the directory of `<live>`.
3. Write `<config>`, owned by the daemon user and writable by no one else:

   ```json
   {
     "journal_dir": "<journal>", "state_dir": "<state>", "live": "<live>",
     "daemon_config": "<daemon config.json>", "unit": "<daemon unit>",
     "health_url": "http://127.0.0.1:<port>/health", "host": "<alias used in alerts>",
     "server_url": "<server>", "collector_url": "<incident collector>",
     "enabled": true, "frozen": false,
     "policy_url": "https://...", "artifact_origin": "https://...",
     "channel": "stable", "version_pin": "", "public_key": "<base64 Ed25519 key>"
   }
   ```

4. In the daemon unit, keep `KillMode=control-group` and `<live>` as
   `ExecStart`, and add:

   ```ini
   Environment=MULTICA_DAEMON_UPDATE_JOURNAL=<journal>
   ExecStartPre=<helper> daemon update-guard --journal <journal> --live <live>
   ```

5. Give the helper its own unit, enabled at boot, so that an interrupted attempt
   is finished after a restart of the host. Do not order it before the daemon
   unit: it starts that unit itself.

   ```ini
   [Service]
   Type=oneshot
   ExecStart=<helper> daemon update-helper --config <config> recover
   ```

To install the approved release, run
`<helper> daemon update-helper --config <config> run`. It defers when the daemon
is not idle.

The collector receives each incident as a JSON `POST` and acknowledges it with a
2xx answer. One attempt can raise more than one result, so deduplicate on `ID`
and `Result` together. An unacknowledged incident is sent again on the next run.

## Disable

Set `"frozen": true` or `"enabled": false`. Nothing new is installed, a freeze
set during an install is honored before the binary is replaced, and `recover`
still works.

To stop managing the daemon, first run `recover` and check that
`<journal>/journal.json` is gone. Then remove the two unit lines from step 4,
the helper unit and `<live>.update-journal`, and reload systemd.

## Roll back

A failed install is rolled back without help, and that release is quarantined if
it was started. To go back from a release that was accepted:

1. Set `"frozen": true`.
2. `systemctl --user stop <daemon unit>`
3. `cp <live>.prev <live>`
4. `systemctl --user start <daemon unit>`

Before unfreezing, publish a newer policy that no longer names the release you
left, or set `version_pin`.

## Blocked

A `blocked` incident means the previous installation could not be proven
healthy, and the unit refuses to start. Restore `<live>` from `<live>.prev` and
check the daemon config, then remove `<journal>/journal.json` and start the unit.
