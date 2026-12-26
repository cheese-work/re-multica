# Machine

RC-719 / v1.1 / A selected; baseline and B retained / 1440 and 390 px


## Purpose

Spot an ordinary daemon reporting sandbox off on an online machine.


## UX reasoning

A gives the warning space directly below identity. B aligns the source and report time in a facts list. The desktop properties rail disappears on mobile, so it cannot carry the only warning.


## UI reasoning

Use one warning triangle with words. The recovery names Pause under New runs and sandbox = true in rc-run.toml on Birch. No switch. Display only a timestamp supplied by the daemon. Do not predict the next start from cached configuration.


## Ergonomics

The reading needs no tap. Keep the existing menu and pause targets at least 44 px and separate from the report.


## States

On shows Sandbox on. Off warns unless the reporting daemon is explicitly for host maintenance. Missing, stale or disconnected reports show Sandbox unknown. Separate standard and maintenance daemons on a shared host.


## Motion

Refresh on new metadata, including changes without a restart. Replace text immediately with no animated warning.


## Accessibility

Announce a change to off once. The warning and owner recovery stay legible in both themes. Never depend on hue or a hover hint.
