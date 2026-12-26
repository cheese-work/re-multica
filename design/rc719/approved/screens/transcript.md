# Transcript

RC-719 / v1.1 / A selected; baseline and B retained / 1440 and 390 px


## Purpose

Read the same start record from Run details in the transcript.


## UX reasoning

A sits next to Runtime. B places the recorded machine first. Avoid a second popover that would require remembering the run.


## UI reasoning

Reuse the existing 320 px popover, with a 16 px viewport margin. The Mode field stays separate from sandbox state.


## Ergonomics

Keep the information button and return focus to it on Escape. Allow text to wrap. The 44 px hit area must not overlap Close.


## States

Use the same immutable report as Runs. Show Unknown for old runs, even if the runtime was removed. Offline does not invalidate a saved start. Errors can reload.


## Motion

Open in place with no new transition. Do not poll current runtime settings from an open popover.


## Accessibility

Link the existing trigger and heading. Read label then value. Keep focus visible and provide a keyboard exit, with no focus on the shield.
