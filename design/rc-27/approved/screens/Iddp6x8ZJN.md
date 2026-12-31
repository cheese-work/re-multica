# RC-27 · Link resolution and retry · doc

[Export](../Iddp6x8ZJN.html)

Link resolution and retry

## Purpose

Find the right visible project and prevent duplicate writes after an uncertain submission.

## UX reasoning

Match by canonical repo identity and visible project IDs. One visible match opens directly; several prompt a choice. A name collision shows the existing repo and lets the user rename the draft.

## UI reasoning

Put the resolved repo path on choice and recovery screens. Show exact existing project names and folder or visibility where helpful.

## Ergonomics

Keep each open action beside its matching project on desktop and directly under it on PWA.

## States

Only visible links are listed or counted. Reuse the same durable attempt key across double submit, reload and retry. Reconcile first; if committed open the existing ID, if still pending wait, if confirmed absent allow retry. Preserve server-side visibility.

## Motion

Instant state changes. In the happy simulation saving is shown for 650 ms to make the state inspectable.

## Accessibility

Announce the condition and recovery in text. Restore focus after choices. Name each project-specific action.
