# Read volume report

## Purpose

Help an Inbox recipient understand unusual workspace reads, identify the request that triggered the alert, and choose the recovery for its sign-in type.

## UX reasoning

Totals come first, then the triggering request, then the API groups. Every sign-in of the same user adds to the total. Direction B put event and identity side by side; A was preferred because its reading order is the same at both widths. Recovery stays inline.

| Case | Next step |
| --- | --- |
| Token, viewer owns it | "If you don’t recognize this activity, review your personal access tokens." Primary action: **Open token settings** |
| Token, viewer does not own it | "The token owner can manage this credential." |
| Browser session, viewer is the reader | "If you did not make these reads, contact your workspace admin. Signing out only clears this browser." |
| Browser session, viewer is not the reader | "Ask {reader} whether they made these reads. Signing out on your browser does not affect theirs." |
| Agent run with an issue | "Open the Execution log on issue {key} and find {run}. If the run is still active and you have permission, select Cancel run, then confirm with Stop run." |
| Agent run without an issue | "This run is not linked to an issue. Ask the agent’s owner or a workspace admin to check it." |

Every case keeps **Mark as unread** and **Archive**.

## UI reasoning

Existing Multica tokens and one table with tabular numerals. Bars compare the visible groups by volume.

## Ergonomics

Targets are at least 44 px. The narrow report wraps identifiers and puts the primary action first when there is one.

## States

Token, browser session, agent run, older alert without details, unknown token or client, viewer without ownership, loading, no route breakdown, load error, offline, archive saving, archive failure and retry. Treat CLI bearer logins as sessions and name the client when known.

## Motion

| Trigger | Property | Duration | Easing | Reduced motion |
| --- | --- | --- | --- | --- |
| Open or go back | Destination and focus | 0 ms | none | instant |
| Archive, mark unread or Undo | Outcome, live status | 0 ms | none | instant |
| Hover, focus, active | Fill, outline, press offset | 0 ms | none | fill and outline only |

## Accessibility

Scoped table headers, visible focus, a keyboard path from the report to its actions, and live status for archive, unread and Undo.
