# One app · Data states

## Purpose

Show how the access list recovers from connection changes and revoked access.

## UX reasoning

Keep errors close to the list. A retry loads fresh authorized data.

## UI reasoning

Use plain text and one recovery action per state.

## Ergonomics

Keep the retry target at least 44 px on all widths.

## States

Loading, empty, load error, offline, revoked source and never-read sample.

## Motion

Clear access instantly on a change of scope, then announce status.

## Accessibility

Use a polite loading announcement and an alert for actionable errors.
