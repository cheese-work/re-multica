# Agents

RC-719 / v1.1 / A selected; baseline and B retained / 1440 and 390 px


## Purpose

Scan All agents for work outside the sandbox before opening an agent.


## UX reasoning

A keeps the result in the always-visible name cell. B trades a wider row for aligned machine comparisons. A tooltip alone would hide a disabled backup on touch.


## UI reasoning

Keep Online independent. In A, the shield, wrench, triangle and question mark share one text edge. B folds its column into the name at narrow widths. Keep name, runtime and backup visible.


## Ergonomics

Use the existing row link with a 44 px minimum target. Wrap long labels. No new target or switch. Keep the status when Runtime is hidden.


## States

All on, ordinary off, approved maintenance off, unknown and mixed are shown together. One unknown plus one on is mixed. Missing order data never earns all on. Show a count and name any off route if the order is long.


## Motion

Update text in place after a daemon report. Keep row order and keyboard focus. Hover affects the row only.


## Accessibility

Read agent name, current machine, backup and state in order. Icons are redundant. Use a visible focus ring and keep the warning text at 200% zoom.
