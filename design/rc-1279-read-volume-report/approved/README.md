# Anomalous read volume report

Design lock for RC-1279. It replaces the one-sentence body of the `read_volume_alert` inbox item with a readable report.

## Record

- **Version:** Doop canvas `mRAnnjvGod`, page `GsmE1PR_TM`, v1.2, index revision `W8hy0cuonY`. The prototype starts at frame `0LN-FgWSJh`. RC-1279 holds the links.
- **Pick:** on 2 January 2027 Cheese chose direction A with three small fixes before the lock, and no second approval (RC-1279 reply `01a2d4e1-4dd6-7a64-8325-8e9cc0dc0aeb`).
- **UX review:** independent PASS on v1.1 (RC-1279 comment `01a2d240-0d03-79da-8da3-83c30979e2fa`). v1.2 adds only the three agreed fixes, which needed no new review. Designer: OpenAI. Reviewer: Anthropic.

Direction B was not chosen and is not exported.

## Build requirements

1. Order: workspace totals, the request that triggered the alert, the top 5 API groups, then the next step and the Inbox actions.
2. The totals cover all of the reader's sign-ins in this workspace up to the alert. The identity block describes only the triggering request. Never imply that one token or session made every read.
3. Count per workspace. Never show the reader's baseline, multiplier or cross-workspace totals.
4. Show route templates only. Never store or show IDs, query strings, content or IP addresses.
5. Rule label: "Sudden spike" or "Hard limit". Show sizes in decimal MB.
6. The next step depends on the sign-in type and the viewer; `screens/read-volume-report.md` has the exact copy.
7. An alert without details keeps its current text. Missing token name, client or route data has its own state and never hides the rest of the report.
8. Respect existing access. Leave out run or issue details that the viewer cannot open.
9. Reflow on the width of the Inbox detail pane, not the window. Targets are at least 44 px.

Token name, client, run, read count, alert time and route totals are not in the alert today and need new collection.

## Frames

The files in `frames/` are exports with synthetic data. `manifest.json` lists each frame ID, update time and SHA-256, plus the revision where the design record has one. Two changes were made on export: the hosted font rules were removed, so text uses fallback fonts, and trailing whitespace was trimmed.

| Screen | 1440 px | 390 px |
| --- | --- | --- |
| Personal access token | `token-1440.html` | `token-390.html` |
| Browser session | `browser-1440.html` | `browser-390.html` |
| Browser session, viewer is not the reader | `browser-viewer-not-reader-1440.html` | `browser-viewer-not-reader-390.html` |
| Agent run | `agent-run-1440.html` | `agent-run-390.html` |
| Agent run, no linked issue | `agent-run-no-issue-1440.html` | `agent-run-no-issue-390.html` |

Also: `token-name-unknown.html`, `token-viewer-not-owner.html`, `inbox-entry-390.html`, `archived-undo.html`, `marked-unread.html`, `controls-and-recovery.html`, `motion.html` and `screen-doc.html`. `token-settings.html` and `token-settings-no-match.html` only simulate the destination; they do not approve a change to token settings.
