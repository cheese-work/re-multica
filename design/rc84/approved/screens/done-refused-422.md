## Done refused · 422

Source: Doop frame `26Sg0HmOgn` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=26Sg0HmOgn)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/done-refused-422.doc.html`](../frames/done-refused-422.doc.html) · screens: [`web`](../frames/done-refused-422.web.html) · [`mobile`](../frames/done-refused-422.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Keep the old status when any OPEN linked PR has close_intent=true and the destination category is done.

### UX reasoning

A retains context. B gives a long list its own view. A toast would lose the blockers before recovery.

### UI reasoning

Keep all PRs in server order. Production links use the returned PR URLs, with repo, number and title. The sample rows stay local.

### Ergonomics

Use 44 px controls. Wrap actions below the list. Keep open returns to the status control.

### States

No block for references, closed PRs, no code or non-done targets. Owners and admins can review a waiver. Hide it for other roles.

### Motion

Replace the pending state immediately. Reduced motion keeps the same scroll position.

### Accessibility

Focus the refusal summary, then PRs, retry and exit. Announce the count and unchanged status together.
