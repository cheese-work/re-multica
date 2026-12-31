# View as · RC-1053

[Doop r2.3](https://doop.congvc.dev/c/mRAnnjvGod?page=K4hdw38UrH) · [Prototype](https://doop.congvc.dev/c/mRAnnjvGod/proto?frame=ezJoe0wuJD) · [Manifest](manifest.json)

Snapshot `_3CrTCYxV6` covers View as and replaces the [r2.2](../README.md) App-room viewer states. Mira Chen appears in both the list and map with App room access only in those states. Keep r2.2 for the other One app and Stop screens.

- SysAdminus gave UX PASS in RC-1053 comment `01a2c4f6-63aa-759e-90c2-0ca6ebfb82c6`.
- Cheese approved Gate 2 on 30 December 2026 in comment `01a2c516-bbeb-7569-bc84-607d122f0771`.
- Desktop starts at `8AIaWJ9EDl` and PWA at `OMh_R_G5aF`. Use Doop for navigation. Local HTML uses expanded components, fallback fonts and a sample app name. Hashes identify the source frames before export.

## Implementation notes

Keep the approved frames intact. In code, mark the signed-in viewer as “you” in the picker, offer Retry offline and explain that some access may be hidden. Show this explanation consistently so it reveals nothing about a particular room.

Only owners and admins can preview. Use the read-only server intersection. Test both widths with an App-only admin viewing Mira. Even though Mira can see more, the result must match the App-room viewer scope, including map nodes and details. Use synthetic examples until RC-1025 supplies live GA4.

## Screen docs

- [App-room viewer · Desktop](screens/app-room-viewer-desktop.md)
- [View as · Desktop and PWA](screens/view-as-desktop-and-pwa.md)

## Frames

| State | Export |
| --- | --- |
| App-room viewer · Desktop | [1440 × 820](frames/app-room-viewer-1440.html) |
| App-room viewer · PWA | [390 × 940](frames/app-room-viewer-390.html) |
| App-room viewer · Repository · PWA | [390 × 1080](frames/app-room-viewer-repository-390.html) |
| App-room viewer · Niko Ellis · PWA | [390 × 1080](frames/app-room-viewer-niko-ellis-390.html) |
| App-room viewer · Patch · PWA | [390 × 1080](frames/app-room-viewer-patch-390.html) |
| App-room viewer · Mira Chen · PWA | [390 × 1160](frames/app-room-viewer-mira-chen-390.html) |
| App-room viewer · Repository · Desktop | [1440 × 820](frames/app-room-viewer-repository-1440.html) |
| App-room viewer · Niko Ellis · Desktop | [1440 × 820](frames/app-room-viewer-niko-ellis-1440.html) |
| App-room viewer · Patch · Desktop | [1440 × 820](frames/app-room-viewer-patch-1440.html) |
| App-room viewer · Mira Chen · Desktop | [1440 × 820](frames/app-room-viewer-mira-chen-1440.html) |
| View as entry · Desktop | [1440 × 820](frames/view-as-entry-1440.html) |
| Choose a person · Desktop | [1440 × 660](frames/choose-a-person-1440.html) |
| Viewing as Niko Ellis · Source list · Desktop | [1440 × 870](frames/viewing-as-niko-ellis-source-list-1440.html) |
| Viewing as Niko Ellis · Repository access · Desktop | [1440 × 870](frames/viewing-as-niko-ellis-repository-access-1440.html) |
| Viewing as Niko Ellis · Niko Ellis reach · Desktop | [1440 × 870](frames/viewing-as-niko-ellis-niko-ellis-reach-1440.html) |
| Viewing as Niko Ellis · Patch reach · Desktop | [1440 × 870](frames/viewing-as-niko-ellis-patch-reach-1440.html) |
| Viewing as Niko Ellis · Mira Chen reach · Desktop | [1440 × 870](frames/viewing-as-niko-ellis-mira-chen-reach-1440.html) |
| Viewing as Mira Chen · Source list · Desktop | [1440 × 880](frames/viewing-as-mira-chen-source-list-1440.html) |
| Viewing as Mira Chen · Repository access · Desktop | [1440 × 925](frames/viewing-as-mira-chen-repository-access-1440.html) |
| Viewing as Mira Chen · Niko Ellis reach · Desktop | [1440 × 880](frames/viewing-as-mira-chen-niko-ellis-reach-1440.html) |
| Viewing as Mira Chen · Patch reach · Desktop | [1440 × 880](frames/viewing-as-mira-chen-patch-reach-1440.html) |
| Viewing as Mira Chen · Mira Chen reach · Desktop | [1440 × 880](frames/viewing-as-mira-chen-mira-chen-reach-1440.html) |
| Viewing as Mira Chen · GA4 access · Desktop | [1440 × 935](frames/viewing-as-mira-chen-ga4-access-1440.html) |
| View as entry · PWA | [390 × 1040](frames/view-as-entry-390.html) |
| Choose a person · PWA | [390 × 620](frames/choose-a-person-390.html) |
| Viewing as Niko Ellis · Source list · PWA | [390 × 1175](frames/viewing-as-niko-ellis-source-list-390.html) |
| Viewing as Niko Ellis · Repository access · PWA | [390 × 1235](frames/viewing-as-niko-ellis-repository-access-390.html) |
| Viewing as Niko Ellis · Niko Ellis reach · PWA | [390 × 1175](frames/viewing-as-niko-ellis-niko-ellis-reach-390.html) |
| Viewing as Niko Ellis · Patch reach · PWA | [390 × 1175](frames/viewing-as-niko-ellis-patch-reach-390.html) |
| Viewing as Niko Ellis · Mira Chen reach · PWA | [390 × 1175](frames/viewing-as-niko-ellis-mira-chen-reach-390.html) |
| Viewing as Mira Chen · Source list · PWA | [390 × 1210](frames/viewing-as-mira-chen-source-list-390.html) |
| Viewing as Mira Chen · Repository access · PWA | [390 × 1290](frames/viewing-as-mira-chen-repository-access-390.html) |
| Viewing as Mira Chen · Niko Ellis reach · PWA | [390 × 1260](frames/viewing-as-mira-chen-niko-ellis-reach-390.html) |
| Viewing as Mira Chen · Patch reach · PWA | [390 × 1260](frames/viewing-as-mira-chen-patch-reach-390.html) |
| Viewing as Mira Chen · Mira Chen reach · PWA | [390 × 1270](frames/viewing-as-mira-chen-mira-chen-reach-390.html) |
| Viewing as Mira Chen · GA4 access · PWA | [390 × 1305](frames/viewing-as-mira-chen-ga4-access-390.html) |
| View as · Search and recovery states | [620 × 1340](frames/view-as-search-and-recovery-states.html) |
| RC-1053 r2.3 · View as prototype index | [790 × 565](frames/view-as-prototype-index.html) |
