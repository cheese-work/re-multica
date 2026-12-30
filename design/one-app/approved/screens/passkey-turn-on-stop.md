# Passkey · Turn on Stop

## Purpose

Confirm the workspace-wide action with one passkey.

## UX reasoning

Use the existing configuration approval pattern with a precise before and after.

## UI reasoning

Summarize the workspace and both effects before the primary button.

## Ergonomics

Use a narrow dialog that fits both desktop and PWA.

## States

Cancel retains server state. Failed or stale requests show the last confirmed status and refresh recovery.

## Motion

Use an instant overlay in the demo. Reduced motion is also instant.

## Accessibility

In product, trap focus while open, support Escape and return focus to the originating action.
