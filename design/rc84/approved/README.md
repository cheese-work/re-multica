# RC-84 approved design · Option A

These are the locked screens for three fork features: S6 (current-user and `@all` mention chips),
S5a (unmerged-PR close guard with an audited waiver) and S7 (linked GitHub reviews and comments
in issue activity). UI pull requests for RC-96 (S6), RC-97 (S5a) and RC-98 (S7) build against these files.

| | |
|---|---|
| Choice | **Option A**: activity stays in time order, and recovery happens inline in the issue |
| Picked | Repository owner, 19 Dec 2026 15:45 ICT (UTC+7), recorded on the RC-84 tracking issue |
| Design | Designer (OpenAI agent) on Doop, version **v1.0** |
| UX review | DevPool (Anthropic agent, a different lab from the designer), UX PASS round 1/3, recorded on RC-84 |
| Version fingerprint | `222d6f336f97846a`: SHA-256 prefix of the sorted LF rows `id updatedAt htmlBytes` for all 40 v1.0 frames |
| Canvas | [RC-84 page](https://doop.design/c/JQmO0HcJLF?page=xrMtOmzlX1) · [prototype from the start frame](https://doop.design/c/JQmO0HcJLF/proto?frame=BZvlaH9IpU) |
| Source baseline | `cheese-work/re-multica` `ab7c17f17` |

The files are the reviewed v1.0 export, copied byte for byte. Nothing was redrawn or edited.
At export time the live canvas fingerprint was `04aa081d97be02b2`. The only change since review
is a layout move of *Waiver states · Web* (`6jRKOc0cxK`) at 08:35 UTC on 19 Dec. Its content length is the
same 5215 bytes and its body markup is identical. Doop filed no new frame version, which it does
for every HTML replace.

## Files

Open any `frames/*.html` file in a browser. Each one is a complete document with its tokens and
component CSS inlined. Fonts load from `doop.design` (Inter) and Google Fonts (Geist Mono).

| Screen | Slice | Web | Mobile | Doc |
|---|---|---|---|---|
| Activity (mention chips, review events) | S6 + S7 | [web](frames/activity.web.html) `BK43XnB9sf` | [mobile](frames/activity.mobile.html) `F3q7JY9Xl8` | [activity.md](screens/activity.md) |
| Second workspace (linked vs External author) | S7 | [web](frames/second-workspace.web.html) `Q9dWCxqHRy` | [mobile](frames/second-workspace.mobile.html) `3jiDPbBtny` | see [review-notes](frames/review-notes.html) |
| Done refused · 422 | S5a | [web](frames/done-refused-422.web.html) `H8lqr6lhPJ` | [mobile](frames/done-refused-422.mobile.html) `Ku4LGL60G-` | [done-refused-422.md](screens/done-refused-422.md) |
| Waiver | S5a | [web](frames/waiver.web.html) `q-KXiJ7hE8` | [mobile](frames/waiver.mobile.html) `QHMD1cJCmo` | [waiver.md](screens/waiver.md) |
| Waiver states (focus, empty reason, list changed, unconfirmed) | S5a | [web](frames/waiver-states.web.html) `6jRKOc0cxK` | [mobile](frames/waiver-states.mobile.html) `G2HLT61n8l` | see [waiver.md](screens/waiver.md) |
| Waiver recorded | S5a | [web](frames/waiver-recorded.web.html) `kjCkgDZpfo` | [mobile](frames/waiver-recorded.mobile.html) `tTAyJWzZCa` | [waiver-recorded.md](screens/waiver-recorded.md) |
| Retry after merge | S5a | [web](frames/retry-after-merge.web.html) `YvLUsszdms` | [mobile](frames/retry-after-merge.mobile.html) `eyLUEbNMFK` | [retry-after-merge.md](screens/retry-after-merge.md) |
| Access changed · 403 | S5a | [web](frames/access-changed-403.web.html) `LizCizZI_8` | [mobile](frames/access-changed-403.mobile.html) `EJoxEAV_f-` | [access-changed-403.md](screens/access-changed-403.md) |
| Non-done | S5a | [web](frames/non-done.web.html) `PdQAnyf3eU` | [mobile](frames/non-done.mobile.html) `My-IBkhYqB` | [non-done.md](screens/non-done.md) |
| Recovery (checking, offline, refresh failed, no reviews) | S5a | [web](frames/recovery.web.html) `aukpzDynGn` | [mobile](frames/recovery.mobile.html) `6mzai6EU4y` | see [done-refused-422.md](screens/done-refused-422.md) |

Shared assets:
- [tokens.css](tokens.css): the 32 tokens the approved frames use, with values from the reviewed export. They match the live canvas. Tokens frame: [frames/tokens.html](frames/tokens.html) `N-AZVuRyFm`.
- [motion.md](motion.md): 9 transitions, each with a reduced-motion fallback. Frame: [frames/motion.html](frames/motion.html) `_AEDF0wyzd`.
- [frames/review-notes.html](frames/review-notes.html) `RnGsIn7NAL`: acceptance rules for identity matching, deduplication and echo exclusion.
- `frames/*.doc.html`: the seven doc frames. Each `screens/<screen>.md` has the same text under the 7 headings.
- [MANIFEST.txt](MANIFEST.txt): frame ID, `updatedAt` at review, `htmlBytes` and the SHA-256 of each exported file.

Not exported:
- Direction B frames: `usFzIi7vIP`, `ch43WxdswJ`, `Me77AzPPer` and `EgoTPISM2o`.
- V reconstructions of current behavior: `QxvCiAgFqW`, `9Ba__Bhlt_`, `NgkeH7XoM4` and `TKBbLNGxOL`.
- The A/B chooser *Start* (`BZvlaH9IpU`) and its doc (`m3ZKA7vu2G`).

All excluded frames remain on the canvas. In the exported screens, *Prototype home* points at `BZvlaH9IpU`.
Every other prototype link stays inside this export. To click through the flow, use the canvas prototype link.

## Notes for the UI pull requests (all P3, from the UX review)

1. "Review comment" uses the amber `pending` tone in Activity but `neutral` in the tokens frame. Pick one.
2. The 403 and Non-done headers drop the sidebar icon and move the status chip next to the breadcrumb.
3. The 422 copy says "You can still choose another active status", but that screen has no control for it. Label the exit "Keep open".
4. *Waiver recorded* shows plain Done and has no waiver badge on the activity row.
5. The dark S6 chips appear only in the tokens frame. Non-admins see a 422 without the waiver. That state is described only in the 422 doc.
6. Keep raw `422` and `403` codes out of the primary user-facing text.
7. Duplicate and echo handling has no screen of its own. An External approval uses the same green badge as a member approval.
8. Sloplint 26b: Button has no `:active` state.
9. Sloplint 63: on Waiver, "Mira Lane · Workspace admin · Fixed sample" should be a byline.
10. Sloplint F3: h1 has no `text-wrap: balance`.

All names and data in the frames are synthetic.

## Verify and roll back

```sh
cd design/rc84/approved
awk '!/^#/{print $4"  "$5}' MANIFEST.txt | sha256sum -c   # 30 files OK
```

This change only adds files under `design/rc84/approved/`. No code, build or CI path reads them.
To roll back, run `git revert <merge commit>`.
