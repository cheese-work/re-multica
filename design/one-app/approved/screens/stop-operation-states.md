# Stop · Operation states

## Purpose

Make Stop enforcement and recovery understandable.

## UX reasoning

Keep the last server-confirmed state through a failed passkey, timeout or lost connection.

## UI reasoning

Differentiate a rejected run, a rejected read and an uncertain setting update with explicit text.

## Ergonomics

Retry and refresh have 44 px targets.

## States

Loading, verifying, read-only, no ending runs, denied run/read, offline and failure.

## Motion

Announce the confirmed state only once the save returns.

## Accessibility

Use status for progress and alert for failures. Roles without change permission have no action.
