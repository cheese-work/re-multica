# Daemon update helper

The helper installs a daemon release that a signed policy approves, and puts the
previous binary back when the new one does not come up. It applies to a daemon
that runs as a systemd user unit on Linux. Other hosts and supervisors are
refused, [launchd](#launchd-on-macos-refused-for-now) included for now. It is off
unless an administrator sets it up.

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

5. Give the helper its own units. The first finishes an interrupted attempt after
   a restart of the host, so do not order it before the daemon unit: it starts
   that unit itself. A stop signals the helper alone (`KillMode=mixed`), and
   `TimeoutStopSec` leaves it room to put the daemon back.

   `multica-update-recover.service`:

   ```ini
   [Service]
   Type=oneshot
   ExecStart=<helper> daemon update-helper --config <config> recover
   KillMode=mixed
   TimeoutStopSec=5min

   [Install]
   WantedBy=default.target
   ```

   `multica-update.service`:

   ```ini
   [Service]
   Type=oneshot
   ExecStart=<helper> daemon update-helper --config <config> run
   KillMode=mixed
   TimeoutStopSec=5min
   ```

   `multica-update.timer`:

   ```ini
   [Timer]
   OnActiveSec=10min
   OnUnitInactiveSec=1h
   RandomizedDelaySec=5min

   [Install]
   WantedBy=timers.target
   ```

6. Load the units, and let them run while the daemon user is logged out:

   ```sh
   systemctl --user daemon-reload
   systemctl --user restart <daemon unit>
   systemctl --user enable multica-update-recover.service
   systemctl --user enable --now multica-update.timer
   loginctl enable-linger
   ```

## Run

The timer installs the approved release. To do it at once, start
`multica-update.service`. Only one helper runs at a time.

The helper exits 0 when there is nothing to do: updates are disabled or frozen,
the approved release is installed or excluded by `version_pin`, the daemon
cannot settle its work within two minutes, or another helper is running. Any other outcome exits non-zero and leaves
the unit failed, including a release that was rolled back and a quarantined
release that the policy still approves.

Before it fetches anything, `run` checks the host, the unit and the daemon. A
stopped daemon or a unit that step 4 does not describe therefore fails the run
even when there is no new release. The running daemon must support managed
drains before the helper can update it automatically.

After staging, the transaction journal holds new claims. The daemon keeps its
runs alive and verifies any unconfirmed terminal outcomes with the server. If
it approves the drain, the helper stops the unit and installs. If it declines
or times out, the helper clears the journal so claims resume, and the timer
can retry on its next run.

A stop signal (SIGINT, SIGTERM or SIGHUP) during an install puts the previous
binary back and does not quarantine the release. If the host goes down before the
previous daemon answers, the attempt stays open rather than blocked; the helper
waits two seconds after a failed start for that signal. If the helper
is killed or exits that way, or the daemon is left stopped, run `recover`.

The collector receives each incident as a JSON `POST` and acknowledges it with a
2xx answer. If the answer is JSON with a `status`, only `accepted` counts, so a
Multica autopilot webhook can be the collector: an incident it ignores or skips,
or whose answer is cut short, stays in the outbox. One attempt can raise more than one result, so deduplicate
on `ID` and `Result` together. An unacknowledged incident is sent again on the
next run.

## launchd on macOS (refused for now)

The adapter has not run on a macOS host, so its preflight refuses every
installation and nothing is downloaded or installed. The layout below is what it
accepts once a macOS host has verified it.

Follow steps 1 to 3 above, with the label of the daemon job as `unit`. Run
`multica daemon autostart disable` so that no unguarded job starts the daemon.

launchd has no hook before a start, so the daemon job runs the guard from
`<helper>`, which then becomes `<live>`. Keep the file at
`~/Library/LaunchAgents/<daemon label>.plist` and do not set `Program` or
`AbandonProcessGroup`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string><!-- daemon label --></string>
  <key>ProgramArguments</key><array>
    <string><!-- helper --></string><string>daemon</string><string>update-guard</string>
    <string>--journal</string><string><!-- journal --></string>
    <string>--live</string><string><!-- live --></string>
    <string>--</string>
    <string><!-- live --></string><string>daemon</string><string>start</string><string>--foreground</string>
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>MULTICA_DAEMON_UPDATE_JOURNAL</key><string><!-- journal --></string>
    <key>PATH</key><string><!-- where the agent CLIs are --></string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>StandardErrorPath</key><string><!-- daemon log --></string>
</dict></plist>
```

The two helper jobs go beside it. `ai.multica.update-recover.plist` finishes an
interrupted attempt at login; `ExitTimeOut` gives a stopped helper room to put
the daemon back:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>ai.multica.update-recover</string>
  <key>ProgramArguments</key><array>
    <string><!-- helper --></string><string>daemon</string><string>update-helper</string>
    <string>--config</string><string><!-- config --></string><string>recover</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>ExitTimeOut</key><integer>300</integer>
  <key>StandardErrorPath</key><string><!-- helper log --></string>
</dict></plist>
```

`ai.multica.update.plist` installs on a timer:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>ai.multica.update</string>
  <key>ProgramArguments</key><array>
    <string><!-- helper --></string><string>daemon</string><string>update-helper</string>
    <string>--config</string><string><!-- config --></string><string>run</string>
  </array>
  <key>StartInterval</key><integer>3600</integer>
  <key>ExitTimeOut</key><integer>300</integer>
  <key>StandardErrorPath</key><string><!-- helper log --></string>
</dict></plist>
```

Load each with `launchctl bootstrap gui/$(id -u) <plist>`, and boot the daemon
job out and in again after editing its file. The jobs run only while the user is
logged in. A guard that refuses a start is retried by launchd and refused again.
Without cgroups, a stop confirms only that the job and its process group are
gone, not a child that left the group. A group a stop could not see empty stays
in `<journal>/launchd.groups`, and every later stop waits for it. After a restart
of the Mac another program can hold that number: check with `ps -g <number>` that
it is not the daemon's, then remove the file.

In the sections below, use these in place of `systemctl --user`:
`launchctl bootout gui/$(id -u)/<label>` to stop or disable a job,
`launchctl bootstrap gui/$(id -u) <plist>` to start it, and remove the helper
plists and the daemon job's guard arguments to stop managing the daemon.

## Disable

Set `"frozen": true` or `"enabled": false`. Nothing new is installed, a freeze
set during an install is honored before the binary is replaced, and `recover`
still works.

To stop managing the daemon:

1. `systemctl --user disable --now multica-update.timer`, then
   `systemctl --user stop multica-update.service`.
2. Run `recover` and check that `<journal>/journal.json` is gone.
3. `systemctl --user disable multica-update-recover.service`, then remove the
   three helper units, the two daemon unit lines from step 4 and
   `<live>.update-journal`.
4. `systemctl --user daemon-reload`
5. `systemctl --user restart <daemon unit>`, so that the daemon drops the journal
   setting.

## Roll back

A failed install is rolled back without help, and that release is quarantined if
it was started. To go back from a release that was accepted:

1. Set `"frozen": true`.
2. Run `<live>.prev --version` and check that it names the release you want.
   After a later attempt that failed, `<live>.prev` is the current release.
3. `systemctl --user stop <daemon unit>`
4. `cp <live>.prev <live>`
5. `systemctl --user start <daemon unit>`

Before unfreezing, publish a newer policy that no longer names the release you
left, or set `version_pin`.

## Blocked

A `blocked` incident means the previous installation could not be proven
healthy, and the unit refuses to start.

1. Set `"frozen": true` and `systemctl --user stop <daemon unit>`.
2. Check `<live>.prev --version`, then `cp <live>.prev <live>`.
3. Check the daemon config, remove `<journal>/journal.json` and start the unit.
