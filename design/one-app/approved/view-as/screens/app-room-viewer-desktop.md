# App-room viewer · Desktop

## Purpose

Explain access within the viewer’s App room.

## UX reasoning

Generate the page from authorized records. The viewer’s list and ring come from the same records.

## UI reasoning

Use one App room ring and show Mira Chen in both the people list and map as App room only.

## Ergonomics

Preserve the same targets and PWA list order.

## States

Shows the viewer’s own scope with the shared loading, empty, error and offline treatments.

## Motion

Use no transition for permission changes. Refresh against the current server response.

## Accessibility

Give the list equivalent information. A scoped empty result has no hidden-room hints.
