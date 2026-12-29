# Apps entry

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=DF9LoADfta)

## Purpose

Find the workspace’s GA4 connection, or learn who can connect it.

## UX reasoning

The app keeps its normal directory and detail routes. A denied member gets the owner’s name and role in place of a control.

## UI reasoning

Standard product header, catalog and workspace connection section. Baseline reconstruction uses main 0d8a2d3b2.

## Ergonomics

Desktop directory uses the workspace sidebar. Phone uses the same reading order in one column. Targets are 44 px.

## States

Directory, available, permission denied, connected and disconnected. A capability denied while editing returns to the denied state and tells the user who can help.

## Motion

Instant navigation. Hover tint 150 ms, ease-out. Reduced motion uses an instant tint.

## Accessibility

App actions have explicit names. State uses text. Focus starts at the page heading on navigation; disabled actions are skipped.
