# RC-27 · Overview and issue creation · doc

[Export](../ecjDjPnA86.html)

Overview and issue creation

## Purpose

Open the correct project, show one attached GitHub resource and let the user create an issue there.

## UX reasoning

Project and attachment are committed together. Checkout and filing report independently. A blocked checkout or unavailable folder leaves issue creation available.

## UI reasoning

Use one reading column for outcomes and a persistent New issue action. Each outcome has a text label and status.

## Ergonomics

Targets are at least 44 px high. On PWA, use one column with the same order; recovery links wrap to separate rows.

## States

Created, opened existing, recovered, checkout denied or pending, folder unavailable or filed, and issue created. Report checkout verified only after an actual read probe in implementation.

## Motion

Instant navigation. When states update in place, preserve focus and announce the changed outcome.

## Accessibility

Do not depend on red or green for status. Move focus to the heading on a screen change. Use a status region for saved and verified messages.
