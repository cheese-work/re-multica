# RC-27 · Manual creation regression · doc

[Export](../OhiYMIhK1V.html)

Manual creation regression

## Purpose

Keep the current project creation source modes and optional settings available through New project.

## UX reasoning

Main 1c7082e9 supports private membership, multiple repo resources and optional per-repo refs. Local source is present on the desktop host only and hidden on web.

## UI reasoning

Baseline is a source-backed reconstruction using the Doop product shell. Source picker, text entry and branch fixtures illustrate the existing model.

## Ergonomics

Manual name focus supports typing immediately. Count entry, source picker, repository selection and Create as four modeled actions, with typing counted separately.

## States

Use a workspace project with one default-branch repo for the baseline count. Regression fixtures cover private, two repos, ref / default branch, and local-only source logic documented from code.

## Motion

Instant transitions in the reference prototype.

## Accessibility

Preserve source picker focus return, visible labels and native form controls.
