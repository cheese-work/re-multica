# Members: Owner and Admin

## Purpose

Set, for the whole workspace, whether Member and Guest see the role summary.

## UX reasoning

The switch sits beside the facts it refers to. Direction B (its own row above the tabs) was not chosen. A separate settings page or modal would make managers leave the Members workflow.

## UI reasoning

Use the existing Settings switch and role facts. Owner and Admin keep all four roles in this guest-enabled sample. Show the saved state at the control.

## Ergonomics

A 48 × 44 px switch target stays on the trailing edge at 390 and 1440 px. Retry appears by the error.

## States

Default on. Pending holds the last saved value and blocks duplicate writes. Success commits the requested value. Failure keeps the previous value. Retry repeats the failed request. Offline uses the same recovery path.

## Motion

The thumb moves in 150 ms with ease-out, and instantly with reduced motion. Feedback appears instantly.

## Accessibility

A native button with `role=switch` and `aria-checked`. Enter and Space activate it. Focus stays on the switch during a save and returns to it after Retry. Results are announced in a polite live region.
