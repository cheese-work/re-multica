# Issue comment

## Purpose

Show the server’s independent review on the exact shell block a member may run.

## UX reasoning

A puts the verdict before the command so readers meet it before Copy. B preserves the reading start and puts the verdict beneath the command. A is recommended because the trade-off favors finding state before copying. An agent-authored PASS in the comment was rejected because it can be forged.

## UI reasoning

Five distinct text labels and a compact icon pair with the existing dark comment treatment. The Unsafe stop instruction sits beside the verdict above the command. Reviewer context stays below the command when supplied. The hidden-character warning spans the block above the command.

## Ergonomics

Desktop retains the current activity and properties columns. At 390 px, Copy stays in the code’s top right; Check, Retry and Copy have 44 × 44 px targets. Long samples wrap without horizontal page scroll.

## States

Unchecked, automatic or manual checking, read-only, writes and unsafe. Failed requests return to unchecked with Retry. Without eligibility, the server may leave a block unchecked. A change to bytes, language, host or user clears the old badge. With the feature flag off, render the current layout.

## Motion

Status, warning and focus changes are instant. The simulated first request fails once so the Retry path can be exercised. Review is simulated throughout.

## Accessibility

Use native buttons, support Tab, Enter and Space, and announce checking and outcome politely. Keep focus on Check through a failed request. If Check still has focus when it disappears, focus the verdict text for Writes and Unsafe, or Copy for Read-only. Never rely on hue or an icon alone.
