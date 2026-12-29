# Numbers report

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=8EVsG1e6gH)

## Purpose

A person in Numbers reads the aggregate for a placed GA4 property. Numbers is private and starts with only the workspace owner.

## UX reasoning

Keep the proof in Numbers. Returning a number during setup would expose it before placement. An unavailable page gives outsiders no name or count.

## UI reasoning

Show the property, linked app, figure, unit and date range together. The room link supplies account, property, app and range.

## Ergonomics

Read the figure and its context in one column at 390 px. Keep the property, figure, unit and range together at both sizes.

## States

Placed report and generic 404 are shown. Decline reads if lookup fails. Agent runs and personal tokens are refused.

## Motion

Reports and unavailable states appear with no animation. Reduced motion is identical.

## Accessibility

Focus the heading on navigation. Announce the figure with its unit and range. Use text to communicate the unavailable state.
