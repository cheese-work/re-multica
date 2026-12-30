# RC-27 · Confirmation · doc

[Export](../Yrk1jCm0Eg.html)

Confirmation

## Purpose

Create one project with the chosen GitHub resource and an optional destination folder.

## UX reasoning

Prefill a readable name from the repo. Suggest the organization folder only when visible and writable. No folder is a valid choice. The attached source is the repo selected at entry.

## UI reasoning

Confirmation has a single primary action. Show visibility and source before submit. Existing manual creation remains available for advanced source options.

## Ergonomics

Project name and folder align in the reading order. A sources the action at the bottom of the form on both sizes.

## States

Editable default, invalid name, submitting and same-name collision with a different repo. For any validation failure leave the draft in view. Controls in the scenario accept edits; destination frames use fixture values.

## Motion

Instant changes. Announce submission politely and move focus to the Overview heading after success.

## Accessibility

Use a native labelled field and select. Expose error via aria-invalid and described-by. Tab order follows repo summary, project name, folder, cancel and create; focus target is never disabled.
