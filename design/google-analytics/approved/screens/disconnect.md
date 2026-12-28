# Disconnect

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=KStd-PmMQN)

## Purpose

Stop Multica reads immediately and show how to remove the remaining viewer grant.

## UX reasoning

Show the immediate loss of GA4 reports in Numbers before passkey confirmation. Keep the Viewer cleanup visible after success.

## UI reasoning

Disconnect preview lists the consequence and the service account. The shared RC-333 passkey prompt confirms the change before the completion view.

## Ergonomics

One destructive action with a distinct Cancel link. Destructive target is 44 px at both widths.

## States

Connected, confirmation, cancelled, disconnected and reconnect. An implementation error must keep the last confirmed status and present Retry.

## Motion

Confirmation and completion are immediate in the prototype. Production waits for confirmed stop before announcing success. Reduced motion is identical.

## Accessibility

Give initial keyboard focus to the title or Cancel in the protected confirmation. After completion announce the changed status and expose the GA4 link.
