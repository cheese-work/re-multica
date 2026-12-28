# Place properties in Numbers

[Source screen doc](https://doop.congvc.dev/c/mRAnnjvGod?frame=Ezw5AwuxkO)

## Purpose

A Numbers room manager with connector rights places verified properties in the private room and links each to an app.

## UX reasoning

Suggest apps by property code. An app-specific project picker would send reports to the wrong destination. Keep the Numbers destination fixed and require a passkey to save.

## UI reasoning

Each pending row shows property, placement status and app. A selected app uses a blue tag with a separate Change app action. The receipt in Numbers shows a sample count with its unit and range.

## Ergonomics

The full property label is tappable. Keep 44 px targets and app controls near their property. Before selection, the disabled Review placement control has a visible instruction.

## States

Pending, selected, app changed, passkey confirmed or cancelled, save failed, placed. The prototype’s recovery index opens the save failure. A verified property can be placed after partial access.

## Motion

Selection and focus are immediate. Show text while saving. Reduced motion uses the same state changes.

## Accessibility

Use native selection, row-associated app actions, a status announcement and preserved choices after failed save. Move focus to the new heading.
