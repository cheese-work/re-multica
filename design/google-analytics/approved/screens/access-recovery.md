# Access recovery

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=M0-KQPuLbe)

## Purpose

Recover from missing scope, lost internet, server failure or an empty GA4 result.

## UX reasoning

Separate Multica right, GA4 Viewer, networking and save failure so the next action is specific. An empty discovery result makes no claim about invisible properties.

## UI reasoning

Use compact inline messages with text and a direct retry or next step.

## Ergonomics

Status text wraps at phone width and stays above the action it refers to.

## States

No properties, GA4 denied, partial access, check failure, offline, placement save failure and member grant failure.

## Motion

Results appear without motion. Retry shows textual progress. Reduced motion follows identical state changes.

## Accessibility

Use alert for blocking failures and live status for incoming results. A new action has a full label and no state relies on color.
