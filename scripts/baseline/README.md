# Baseline capture (RC-454)

Captures a screen from the running app at one commit and compares it pixel by pixel.

    BASELINE_HOST=user@host scripts/baseline/run.sh <commit> <version> [out-dir]

The host needs Docker. The stack is throwaway, the data is made up, and the run fails
under 99.99% equal (tolerance 2 of 255 per channel; do not raise it).

Set `BASELINE_CHROMIUM` if Playwright's own Chromium is not installed.

## Publish to Doop

    node scripts/baseline/publish.mjs <out-dir>/<screen> "<frame name>" <width> <height> <x> <y> [frame id]

Uses the Doop token in `~/.claude.json` (the owner allowed this for Baseline frames) and compares
Doop's own export with `app.png`. Do not upload fonts from a capture: the canvas font library is
shared by every frame, and a subset file under `Inter` removes Vietnamese from the others.

Issue detail 1440 at 66d18dc46: 99.9985% locally, 98.6338% in Doop's export (same layout; text
edges and the folder emoji differ). The other screens wait until the owner decides about that.

## Screens

Done: Issue detail 1440.

| Next (1440 and 390) | Needs from the sample data or the tool |
| --- | --- |
| Issue detail 390 | Nothing new. |
| Issues | More issues in every status, with mixed priority and assignee. |
| Inbox | Unread items of several types; one opened. |
| Chat | Messages and an agent reply in a session (sessions are empty now). |
| Agents | Skills and a run history per agent. |
| Machines | A second runtime, one offline, with usage rows. |
| Settings | A second member and an invitation. |
| Changelog | No data. |
| Sign in | Capture without a token (`capture.mjs` always sets one). |

`run.sh` uses one `ready` text for all screens; each new screen needs its own.
