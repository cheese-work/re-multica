# View as · Desktop and PWA

## Purpose

Let an owner or admin verify what another person can see for this app.

## UX reasoning

Open View as from One app, pick a person, inspect the shared access, then exit. The list and map use the same filtered data. Keep the control on One app so the preview’s scope is clear.

## UI reasoning

The status bar names the person, states the view is read-only and keeps Exit view visible. The server intersects the signed-in viewer’s access with the selected person’s access before returning rows, counts, edges or detail. Keep the original identity. The participant list reveals no room memberships. For an App-only admin selecting Mira, the visible resources are the App-only subset.

## Ergonomics

Use 44 px controls and keep the list first on phone. Keep the scope bar visible above focused rows and source details. Product focus starts on Search people when choosing, moves to the view status when opening a preview and returns to View as on exit.

## States

Only owner and admin see the entry. Cancel preserves the current view. Reject mutations and direct preview requests from other roles on the server. Pending, offline, revoked and failed scopes hide prior preview content. No URL or shared cache carries preview state. Retry rechecks authorization. The prototype uses sample results.

## Motion

Open, apply, switch and exit instantly. Reduced motion uses the same instant transitions. Restore the original scroll position on exit.

## Accessibility

Use explicit labels and visible focus. Announce the selected person and fetch status to assistive tech. In product, Escape clears the search first, then cancels the picker. Use semantic headings and offer the same inspection in the list as in the map.
