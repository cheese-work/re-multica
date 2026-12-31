# RC-333 · Non-owner configuration card · doc

[Doop source](https://doop.congvc.dev/c/mRAnnjvGod/proto?frame=oBNEUKok-w)

## Purpose

In a shared issue, tell members who can approve and let them send a reminder while the request is pending.

## UX reasoning

Show the workspace owner’s name and role at the point of follow-up. The owner can open the shared issue from their inbox.

## UI reasoning

The waiting card and the inbox notice show generic copy with no proposed values. The inbox notice is limited to one per request in each rolling 24-hour window.

## Ergonomics

Remind and the inbox row each have a 44 px minimum target. The timing note wraps on phones.

## States

Remind opens Reminder sent in the preview. During delivery, show Sending… and prevent repeat clicks. On failure, show Couldn’t send the reminder. Try again. During the cooldown, show when the next reminder is available.

## Motion

Show the sent confirmation immediately, including with reduced motion. Doop simulates the send by opening the matching frame.

## Accessibility

Use visible keyboard focus on Remind and the inbox row. Announce the result politely. Keep focus on the control during delivery and on retry. Focus the confirmation on success.
