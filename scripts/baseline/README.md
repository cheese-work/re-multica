# Baseline captures (RC-454)

Keeps the configured Doop Baseline page equal to what a deployment shows.
After a deploy, with the version and commit from `/health`:

    export BASELINE_HOST=user@docker-host
    scripts/baseline/run.sh <commit> <version> out/baseline
    node scripts/baseline/publish.mjs out/baseline <commit>
    git push origin <commit>:refs/heads/doop-baseline   # only when every screen passed

`run.sh` builds the commit on a throwaway Docker stack, seeds made-up data, captures every screen in
`screens.mjs` at 1440 and 390, compares each capture pixel by pixel with the app in the same browser,
and removes the stack. A screen passes at 99.99% equal (tolerance 2 of 255 per channel; do not raise
it). Set `BASELINE_CHROMIUM` if Playwright's own Chromium is not installed.

## The job that does this by itself

`auto.mjs` runs the steps above when `/health` reports a commit with UI changes that
`doop-baseline` does not have. It runs one at a time, does nothing for a recorded commit, waits when
the Docker host is unreachable, and on a failure publishes no branch move and comments once (retried
until delivered) on
[RC-461](https://congvc-e5.taila6fa8a.ts.net:38443/rc/issues/RC-461). State, logs and pictures are in
`~/.local/state/multica-baseline`. A stack it left on the Docker host is marked as its own there and
removed on the next run; a stack started by hand is left alone. It never force-pushes, so a rollback needs a person.

    BASELINE_HOST=user@docker-host BASELINE_LIVE=https://deployment node scripts/baseline/auto.mjs

On the MacBook, after review and merge: copy `job.plist` to
`~/Library/LaunchAgents/work.cheese.doop-baseline.plist`, fill in its placeholders (`REPO` is a clone
of this repository that stays on `main` with `pnpm install` done), and run
`launchctl bootstrap gui/$(id -u) <that file>`. It needs `gh` and `multica --profile re-cheese` signed in, and an SSH agent that signs without a
prompt. Secretive refuses while the screen is locked: the job then waits and runs after unlock.

To work on a failing screen (`failed.png` or `diff.png` shows why):

    BASELINE_KEEP=1 scripts/baseline/run.sh <commit> <version> out/baseline
    BASELINE_REUSE=1 BASELINE_KEEP=1 scripts/baseline/run.sh <commit> <version> out/baseline runtimes

Leave out `BASELINE_KEEP` on the last run so the stack is removed. To add a screen, add it to
`screens.mjs` and `titles.json`, and give `seed.mjs` what it needs to show.

## Publishing

`publish.mjs` requires `BASELINE_DOOP_CANVAS_URL` (an HTTPS Doop canvas URL with `?page=<id>`)
and `BASELINE_DOOP_MCP_SERVER` (the matching entry in `~/.claude.json` under `mcpServers`).
Use the destination's authenticated Doop binding for that entry. The publisher rejects the legacy
host for both settings and sends credentials only to the configured MCP endpoint.
It creates one frame per passing screen, named for the commit, in new columns to the right; running
it again updates those frames. Older frames are left alone.

It also records how Doop's own PNG export differs (`published.json`). That number is information,
not a pass condition: Doop's renderer draws text and emoji differently. It uploads no fonts, because
the canvas font library is shared by every frame and a subset under `Inter` removes Vietnamese.
