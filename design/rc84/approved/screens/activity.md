## Activity

Source: Doop frame `LHvL5WDGV6` ([open](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1&frame=LHvL5WDGV6)) · RC-84 · v1.0 · A and B · Web and mobile  
Export: [`../frames/activity.doc.html`](../frames/activity.doc.html) · screens: [`web`](../frames/activity.web.html) · [`mobile`](../frames/activity.mobile.html)

Text copied verbatim from the doc frame. Direction B and V are referenced only as rejected options.

### Purpose

Find self and broadcast mentions and identify which GitHub user wrote each linked PR event.

### UX reasoning

A keeps the issue timeline intact. B clusters related work but obscures sequence. Matching display names could impersonate members.

### UI reasoning

Recipient uses a solid fill, cloned across line wraps. B adds an underline. ReviewEvent keeps author, origin, time, badge and text together.

### Ergonomics

Read in a single column. Mark done represents the existing status picker selection. The minimum action height is 44 px.

### States

Resolve the current member ID or all token only. Leave code, plain text and lookalikes alone. No session means ordinary text. An unlinked author gets External.

### Motion

No pulse. Preserve the reader’s position as new events arrive.

### Accessibility

Read “mentions you” or “everyone” with the label. Announce badge and origin with each author. Keep the text readable without color.
