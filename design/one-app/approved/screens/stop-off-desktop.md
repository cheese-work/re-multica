# Stop off · Desktop

## Purpose

Let a workspace owner or admin stop new runs and connector reads.

## UX reasoning

Make the workspace scope clear before requesting a passkey. Keep the older automatic pause in its existing setting.

## UI reasoning

Show the current Stop state above the action and names of runs still ending.

## Ergonomics

Use an explicit labeled action and 44 px minimum target on both widths.

## States

Off initially. On lists runs ending or the empty state. Members get read-only status. See the Stop state board.

## Motion

Switch state after server acknowledgement. Announce the new value and list update.

## Accessibility

Focus the passkey dialog and return focus on cancel. Use text for On and Off, and expose status via a live region.
