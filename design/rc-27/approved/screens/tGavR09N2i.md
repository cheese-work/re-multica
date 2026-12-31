# RC-27 · Flow comparison · doc

[Export](../tGavR09N2i.html)

Flow comparison

## Purpose

Compare setup from the selected repository with the current manual creation path.

## UX reasoning

A opens a focused prefilled form and keeps the repo visible through confirmation. B expands the repo row in place. A is recommended because the setup is easier to scan at both widths. Immediate create was rejected because the user must be able to edit the name first.

## UI reasoning

Use the current shell, source picker and Overview hierarchy from main 1c7082e9. A gives the repo its own summary. B anchors the form under the selected row. From the repository row, both take 2 modeled clicks, including confirmation. From Projects, either takes about 4 via Settings and Repositories. The manual path takes 4 modeled clicks from Projects including source selection, plus typing the project name.

## Ergonomics

Desktop and PWA show a 44 px minimum action target. Use the full available width for confirmation on a phone.

## States

Visible repo, empty list, offline, existing link and multiple visible matches. The comparison uses synthetic Northwind data.

## Motion

Instant screen change. Preserve scroll and restore focus to the repo action on cancel.

## Accessibility

Keep the repo path and action label in the same logical row. Focus the form heading or the project name on entry. Use text alongside icons.
