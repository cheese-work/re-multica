## Non-done

Source: Doop frame `EWx1qqRzaO` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=EWx1qqRzaO)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/non-done.doc.html`](../frames/non-done.doc.html) · screens: [`web`](../frames/non-done.web.html) · [`mobile`](../frames/non-done.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Show an allowed status change with two PRs still open.

### UX reasoning

The guard only applies to done. A global lock would also stop legitimate work.

### UI reasoning

Use the actual workspace status label. In review is a sample active destination.

### Ergonomics

Read status before both PRs. The return control is 44 px tall.

### States

Any permitted non-done target passes this guard. Other authorization rules still apply.

### Motion

Update after confirmation with no movement.

### Accessibility

Announce the new status once. Keep the PR state visible in text.
