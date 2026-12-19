## Access changed · 403

Source: Doop frame `yEVAKd7vYQ` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=yEVAKd7vYQ)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/access-changed-403.doc.html`](../frames/access-changed-403.doc.html) · screens: [`web`](../frames/access-changed-403.web.html) · [`mobile`](../frames/access-changed-403.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Recover when a member loses admin access or an agent attempts a waiver.

### UX reasoning

Disable bypass at the server. A retry loop for forbidden actions would trap the user.

### UI reasoning

Keep status and both PRs visible. Show ordinary next actions only where permitted.

### Ergonomics

Place Move to review before retry. Both controls are at least 44 px high.

### States

A 403 leaves status unchanged. Remove the waiver option. Agents receive the same refusal even with an admin owner.

### Motion

Replace the form immediately. No movement under reduced motion.

### Accessibility

Announce the restriction, move focus to the summary and keep the ordinary exit available.
