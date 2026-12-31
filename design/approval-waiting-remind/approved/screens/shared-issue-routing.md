# Shared issue routing · doc

[Doop source](https://doop.congvc.dev/c/mRAnnjvGod/proto?frame=US4lQReREx)

## Purpose

Direct a member from a private chat to an issue the workspace owner can open.

## UX reasoning

File the request in the shared issue without carrying over private chat content.

## UI reasoning

Name the approver as Mai Trần, workspace owner. In private chat, show only the next step. Waiting for approval and Remind appear on the shared issue after filing.

## Ergonomics

Give the next step room to wrap at phone widths.

## States

Private chat shows Ask in a shared issue. A pending shared request shows Waiting for approval. Remind switches to Reminder sent.

## Motion

Replace the message immediately. The flow uses no animation.

## Accessibility

Use a text heading and an explicit next step. The waiting view in the issue is keyboard operable.
