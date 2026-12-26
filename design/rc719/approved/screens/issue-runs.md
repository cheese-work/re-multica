# Issue runs

RC-719 / v1.1 / A selected; baseline and B retained / 1440 and 390 px


## Purpose

Check the actual sandbox state of a specific run in the expanded Runs row.


## UX reasoning

Use the start record even if the machine later changes. A adds one fact beside time. B separates the launch evidence from cost and status.


## UI reasoning

Keep the issue’s existing disclosure. The 14:02 run on Birch has an on record. The collapsed 13:50 run started outside the sandbox and shows the warning icon and label. The 11:15 run has none. Neither reads the 14:30 machine setting.


## Ergonomics

Preserve the chevron and keyboard disclosure. Enlarge the hit area to 44 px. Keep launch details in the mobile column without horizontal scroll.


## States

Recorded on, ordinary off, maintenance off and missing are distinct. A failed read can retry. A legacy run with no report stays unknown after a successful read.


## Motion

Use the existing disclosure cadence. Open immediately for reduced motion. Updating a daemon cannot animate or rewrite this reading.


## Accessibility

Keep aria-expanded and aria-controls. Read Sandbox at start before its value. Preserve focus on collapse. A missing report has a visible explanation.
