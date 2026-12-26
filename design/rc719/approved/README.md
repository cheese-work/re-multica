# RC-719 approved design: A beside the name

Read-only sandbox visibility for agents, machines and saved run starts.

- Canvas: https://doop.design/c/JQmO0HcJLF?page=f98sUHSRsk
- Prototype: https://doop.design/c/JQmO0HcJLF/proto?frame=DxiYpqD0DL
- Locked revision: **v1.1, 2026-12-26 15:15:10.854 UTC**.
- Designer: OpenAI. Synthetic source baseline: `b67499ae2`.
- Owner selected A on v1.0 (2026-12-26 08:16:39.464 UTC), pick record
  `01a2b2e1-bb09-720f-ad42-2f68d23d4934` on RC-719.
- Independent UX PASS: ReviewMan (Anthropic), same v1.0, record
  `01a2b237-5fe2-7e9e-9b63-ac977d27b3c7`.
- Authorized corrections: record `01a2b2e2-6109-7dbc-ac0b-008429dc58dd`;
  completion: `01a2b2ec-7eba-7048-8be4-531cf5b32c43`.
  These preserve A's layout and frame IDs and require no second UX review or pick.
  **No new UX PASS is claimed for v1.1.**

## Contents

24 A screens cover Agents, Agent detail, Machine, Issue runs, Transcript and
Runtimes at 1440 and 390 pixels, in light and dark themes. The two state specimens,
motion frame, six original screen-doc frames, readable screen docs, component
definitions and tokens are included. B, Baseline, the navigation index, Report
cases and Verify/Refuse remain on the live canvas and are excluded from this lock.

`frames/*.html` are unchanged expanded Doop exports, with component markup and
tokens resolved by Doop. Fonts require access to doop.design. Preview navigation
still targets the live canvas; use the prototype above for the complete flow.
`source-frames.json` records each source ID, dimensions and update time.
`SHA256SUMS` detects local export changes.
Use the 390 light frames as the mobile spacing reference for both themes; the
390 dark exports (except Runtimes) omit a spacing CSS block present in light.

## Required behavior

- Machine reports use Sandbox on / Sandbox off / Sandbox unknown.
- Agents use In sandbox / Outside sandbox / Sandbox unknown; runs use
  In sandbox / Outside sandbox / Unknown. Mixed runtime orders
  retain the state of every machine. Only an explicit maintenance report earns
  Host maintenance, outside sandbox; never infer maintenance from an agent's name.
- Match both daemon and runtime ID when several runtimes share a host. An off
  report without an explicit maintenance purpose always warns.
- Missing, stale or disconnected reports remain unknown. A warning survives on
  an unassigned machine and on the collapsed row of an outside-sandbox run.
- Refresh the agent, machine and runtime list when a report changes without a
  restart. Saved launch states remain unchanged; legacy launches remain unknown.
- Recovery names the existing Pause and `sandbox = true` in `rc-run.toml`.
  No sandbox switch is introduced. Cost breakdown uses h2.

## Implementation proof still owed

This lock changes no product code. Keyboard/screen-reader behavior, real launch
capture, report freshness, 1440/390 browser proof, on/off/unknown tests, and the
fork feature entry belong to implementation. Deployment requires separate
authorization, followed by real host verification and a shipped Doop Baseline
update. Synthetic samples are not evidence of a host's actual sandbox state.
