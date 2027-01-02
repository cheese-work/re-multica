# Members: role pickers

## Purpose

Keep the capability facts available where a manager chooses a role.

## UX reasoning

Reuse the facts in place. The switch controls only the separate summary.

## UI reasoning

The row picker and the invite picker use the same facts as the table. Admin gets no Owner choice. Owner and Guest facts follow the built-in capability set. Keep the product's invite order: Member, Admin, Guest.

## Ergonomics

Keep the full label and facts visible with the menu inside the mobile viewport. Each row has a target of at least 44 px.

## States

Show the current role and the available choices. Keep role eligibility, the last-owner guard and the existing confirmations. The prototype preview applies no role change.

## Motion

Existing picker timing. The prototype preview opens and closes instantly.

## Accessibility

Menu options stay in the tab sequence. Escape closes the picker. Focus returns to the trigger after it closes.
