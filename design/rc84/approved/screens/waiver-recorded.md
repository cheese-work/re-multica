## Waiver recorded

Source: Doop frame `NbN2zbwPeg` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=NbN2zbwPeg)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/waiver-recorded.doc.html`](../frames/waiver-recorded.doc.html) · screens: [`web`](../frames/waiver-recorded.web.html) · [`mobile`](../frames/waiver-recorded.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Confirm closure and leave durable evidence of the exception.

### UX reasoning

A disappearing toast would hide the reason and could suggest both PRs merged.

### UI reasoning

Reuse Activity. Record the actor, time, reason and affected PRs in issue_activities.

### Ergonomics

The reason wraps above both PRs. Keep 44 px targets clear of the text.

### States

Show Done after the immutable audit write succeeds. On uncertain results reload before resubmitting. Reopening keeps history.

### Motion

Insert once without scrolling a reader away. Reduced motion is instant.

### Accessibility

Announce closure with the waiver and open PR count. Keep audit text selectable.
