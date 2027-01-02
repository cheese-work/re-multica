# Members: Member and Guest

## Purpose

Show only the signed-in viewer's permitted actions while the summary is on.

## UX reasoning

A Member sees the owned-agent fact. A Guest has no permitted action in this summary, so a Guest sees no card. This was the pick recorded for the lock. It applies to a Guest who can reach Members under the existing rules.

## UI reasoning

The role facts and the member list share one width. Without the summary, the list follows the search field.

## Ergonomics

The 390 px layout fits without horizontal scrolling. The member list keeps its usual reading order.

## States

Member with the summary on or off. Guest without a card in both positions. Settings access follows the existing route guard.

## Motion

No animation when the summary appears or disappears.

## Accessibility

When hidden, the summary is absent from the DOM and the accessibility tree. The member list stays readable as text.
