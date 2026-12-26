# Agent detail

RC-719 / v1.1 / A selected; baseline and B retained / 1440 and 390 px


## Purpose

Tell which destination is in a sandbox when an agent has backups.


## UX reasoning

The current runtime alone can hide a risk. A puts a summary at the top and a label on each route. B groups reports above Now for quick comparison.


## UI reasoning

Match the agent identity and Where it runs section. Use the same machine names as the ordered list. Never identify maintenance from a display name.


## Ergonomics

Keep assignment and machine management separate. Status text wraps inside each row. Maintain 44 px on the existing links. The mobile summary precedes scrolling.


## States

Read each daemon independently. Mixed on and off, partial reports and an unassigned runtime stay explicit. An error shows unknown with recovery. A disconnected row cannot inherit a sibling’s state.


## Motion

Replace the changed reading and summary together. Keep the previous focus position. No pulsing indicators.


## Accessibility

Give the machine and role before each state. Announce changed summaries politely once. Do not add a tab stop to static text.
