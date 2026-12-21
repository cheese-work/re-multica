## Waiver

Source: Doop frame `a2sv2rGRP5` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=a2sv2rGRP5)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/waiver.doc.html`](../frames/waiver.doc.html) · screens: [`web`](../frames/waiver.web.html) · [`mobile`](../frames/waiver.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Let a human workspace owner or admin close one issue with a permanent explanation.

### UX reasoning

Keep the reason and PR set together. A single bypass button risks an unaudited close.

### UI reasoning

Show both targets and the actor again. The sample fixes a reason so the receipt always matches. Editable variants are on the state sheet.

### Ergonomics

Keep Cancel beside the 44 px confirmation. Return to the refusal with no write on cancel.

### States

Require a trimmed reason. Recheck role and blockers on submit. Changed scope needs a fresh decision. Save once with allow_unmerged_pr_close and reason.

### Motion

Replace the button label while pending. No animation or optimistic Done.

### Accessibility

Label the required field. Associate the error and focus the field after invalid input. Preserve the draft on network failure.
