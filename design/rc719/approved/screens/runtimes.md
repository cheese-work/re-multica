# Runtimes

RC-719 / v1.1 / A / 1440 and 390 px / Synthetic reports


## Purpose

Spot sandbox off in Runtimes even when a machine has no assigned agents.


## UX reasoning

Reuse A’s beside-name reading in each existing machine row. Maple has zero agents; its warning must remain visible. Reject hiding the report inside details or a tooltip.


## UI reasoning

RuntimeSandboxRow reuses SandboxReading and the app tokens. Sandbox on, Sandbox off and Sandbox unknown describe machines. Outside sandbox describes agents and saved run starts.


## Ergonomics

All five synthetic machines fit at 1440 and 390 px in both themes. The preview footer opens Birch with a 44 px target. App rows are static samples.


## States

Cedar: on. Birch and unassigned Maple: ordinary off. Elm: explicitly reported host maintenance off. Ash: offline and unknown. Availability never proves sandboxing. Loading says Checking sandbox; empty says No machines connected; read errors say Sandbox unknown with Retry using the existing list recovery. Shared state specimens remain on Components and Report cases.


## Motion

No new transition. Preview navigation is instant; reduced motion is also instant. A refreshed daemon report replaces text without moving rows or focus.


## Accessibility

Use text and SVG icon together. Body contrast is at least 4.5:1. Preserve existing list semantics and focus order during implementation; announce off once. Preview buttons have visible instant focus. No switch.
