## Retry after merge

Source: Doop frame `s7Iroh3r0h` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=s7Iroh3r0h)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/retry-after-merge.doc.html`](../frames/retry-after-merge.doc.html) · screens: [`web`](../frames/retry-after-merge.web.html) · [`mobile`](../frames/retry-after-merge.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Show closure following a fresh server check of the blockers.

### UX reasoning

Approval alone cannot establish a merge. A local success guess risks premature closure.

### UI reasoning

Show Merged for each verified PR. Keep waiver language out of ordinary history.

### Ergonomics

Put result above the list and keep the 44 px return target in reach.

### States

Merge to base or confirmed inclusion by a merged stack head clears that contribution. A separate open child still blocks its own issue. A remaining blocker returns 422.

### Motion

Update in place on success. Reduced motion uses no transition.

### Accessibility

Announce Done once. Text labels distinguish merged and waived outcomes.
