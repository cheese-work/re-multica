# Group by reason

Source frame `JQs0acWpz3` at `2026-12-30T10:03:12.457Z`.

## Purpose

See what is still running, whether it can move, and where to set a backup.

## UX reasoning

Put missing backups first, then other runs staying here, then runs with a backup or a final outcome. Keep one row per run. Show Backup settings on the first affected row for each agent. Each eligible run keeps its own move action. A filter was rejected because it would add an action and hide runs.

## UI reasoning

Use headed groups with counts so scope remains visible while scanning. Keep each issue link in its own run row. Recompute membership after an action so only the selected run shows Moving. Other runs by the same agent can now show the saved backup. Name the machine on each action when destinations differ.

## Ergonomics

Targets are at least 44 px high. At 390 px, pair identity and status, with actions below them. Let long issue titles and translated text wrap.

## States

Running, paused, moving, moved and finished. See Shared states for load, empty, errors, offline, read-only and other stay reasons. Use singular or plural based on run count, including in the sandbox daemon. For each other stay reason shared by two or more active runs, show its explanation and affected count once. Show a reason specific to one run in its row. Moving, moved and finished runs are counted by lifecycle only. Give each repeated reason its own group.

## Motion

State changes update immediately. Keep focus stable when polling. Links open the corresponding destination without a transition.

## Accessibility

Use semantic run lists, labels with agent context, visible focus and text statuses alongside decorative SVG. Send Backup settings directly to Where it runs and focus its heading. Agent and issue links still open their respective destinations.
