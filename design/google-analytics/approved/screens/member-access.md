# Member access

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=n6dPeAyPHT)

## Purpose

Let the workspace owner grant and remove the exact team app right for one member.

## UX reasoning

Use the existing member action menu. Capability edits belong to the member, independent of the workspace role picker.

## UI reasoning

Inline member identity and current permission, a single grant action, removal confirmation and a success receipt.

## Ergonomics

The action and confirmation are reachable on a 390 px frame. Targets are 44 px and the person’s name stays in view.

## States

Off, On, grant failure, confirmation, removed. Owner only. A failed update preserves the last confirmed permission.

## Motion

The shared RC-333 passkey prompt precedes grant and removal. Pending saves use text. Receipt announcements do not wait on motion. Reduced motion removes hover transitions.

## Accessibility

The status uses On/Off text and identifies Sam as a workspace member. Focus returns to the member row and capability status after success.
