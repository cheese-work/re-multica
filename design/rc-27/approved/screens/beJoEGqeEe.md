# RC-27 · Checkout and folder recovery · doc

[Export](../beJoEGqeEe.html)

Checkout and folder recovery

## Purpose

Resume only the step that failed on the existing project.

## UX reasoning

Workspace denial starts on an existing project with an attached GitHub URL outside the workspace repository list. Separate workspace authorization, GitHub installation scope and folder filing. Inline approval follows RC-16 for eligible reviewers. Recheck current authority, policy, target and scope on decision and on use.

## UI reasoning

Workspace admin link targets /[workspaceSlug]/settings?tab=code&amp;section=repositories . Use Add → Choose from GitHub, select paperkite-labs/beacon-api and choose Import. Show the saved repository before offering Verify checkout. Inline approval explicitly authorizes the same import when policy permits. For GitHub scope, open Configure for the workspace’s connected installation and select the exact repo under Repository access. The player opens simulated destinations.

## Ergonomics

Expose a 44 px recovery action near the status. On mobile reveal the same action in the result sequence.

## States

Workspace denied, GitHub denied, request pending, authorized approval or decline, retry still denied, verified, folder unavailable, choose another folder, moved. If policy requires verification, use RC-16’s preflight. Where inline approval is unavailable, route to the matching admin step.

## Motion

Instant disclosure and updates. A repeat check refreshes checkout alone. It never repeats an apply or project create.

## Accessibility

Keep checkout and folder feedback independently announced. Keep the destination visible after moving. Authorization verification returns focus to the requesting control.
