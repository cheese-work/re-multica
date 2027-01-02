# Settings General · desktop and PWA

[Approved screen documentation](../frames/BGmkgAiaiV.html)

## Purpose

Owners and admins can see and manage agent run admission from one section.

## UX reasoning

Open the panel through “Pause or stop…” to see what each action blocks.
Keep Stop reachable during Pause. Clearing Stop returns to Pause when it is
still set. A single row gives the current state before the panel opens.

## UI reasoning

Place Agent runs after workspace details using the existing Settings card
and row styles. Reserve the filled red action for “Stop with passkey”.

## Ergonomics

Use 28 px buttons with a desktop mouse and 44 px controls for touch.
Stack controls at narrow widths. Use 16 px field text on phones.

## States

Cover Running, Paused, Stopped and Stopped with Pause still set. The companion
frame covers loading, failed read, offline, member access, waiting for passkey,
passkey dismissed, missing passkey and failed save. Use native `disabled` on
the confirmation button while waiting for a passkey.

## Motion

Use the [motion table](../frames/TcJDMxNBmp.html) for the panel and state
transitions. Show changes immediately with reduced motion.

## Accessibility

Focus the selected radio when opening the panel. Use arrow keys within the
radio group. Cancel and Escape return focus to the opener. While the prompt
is open, return focus to Cancel and skip the disabled confirmation button.
Announce state changes and errors. Preserve the old Workspace Stop and
Dispatch Pause anchors. Check focus and contrast in both themes in the UI PR.
