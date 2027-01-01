# Verification states

## Purpose

Compare verification outcomes, independent warning, and adjacent blocks with different server records.

## UX reasoning

Keep evidence attached to its own sample. The Unsafe verdict tells people to stop before they reach the command or Copy. A write verdict does not grant permission; the existing decision card remains below it.

## UI reasoning

Place the reviewer and short summary where provided. The warning states what was found in plain text, including U+202E in the example. The visible [U+202E] token is illustrative.

## Ergonomics

Show cases in two columns on desktop and one on mobile. Keep Check, Retry and Copy at 44 px minimum even when stacked.

## States

Examples include hover and keyboard focus, pending with repeat submission disabled, retry, a verdict without reviewer details, warning with read-only, and an edited block. Pending and Retry are interactive on both A and B.

## Motion

No mock waiting time in the state examples; no entrance animation or layout transition.

## Accessibility

Use real labels and adjacent help, preserving text in monochrome. Announce the per-block update only. When a focused Check disappears, focus Writes or Unsafe verdict text, or Copy for Read-only.
