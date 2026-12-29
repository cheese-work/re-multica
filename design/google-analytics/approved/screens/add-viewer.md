# Add Viewer

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=MPW9UYjPm_)

## Purpose

A GA4 administrator adds the service account as Viewer, checks access and stops at Not placed yet.

## UX reasoning

Email, role, GA4 destination and check action stay together. A generic sign-in would take the user through the wrong account flow.

## UI reasoning

One access section with a copy field and a separate GA4 link. One primary action checks the grant.

## Ergonomics

Copy and Check access targets are 44 px. Email wraps on a narrow phone. The GA4 link remains adjacent to the instructions.

## States

Initial, copied, checking, no properties, GA4 denied, offline and check failed. Verified and partial results list access only. Pending properties provide no report figures.

## Motion

Check changes immediately to a textual busy state. Prototype advances after one second. Results use the status message; reduced motion uses the same text with no animation.

## Accessibility

Copy result and check progress announce politely. Errors use alert. Return from the external tab to the same setup state.
