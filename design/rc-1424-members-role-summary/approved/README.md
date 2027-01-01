# Members role-summary switch

Design lock for RC-1424. It feeds the implementation in [#656](https://github.com/cheese-work/re-multica/pull/656) (RC-1308).

## Record

- **Version:** Doop canvas `mRAnnjvGod`, page `9t7L7y9kDD`, v1, prototype index revision `xNKCChy58O`. [Prototype](https://doop.congvc.dev/c/mRAnnjvGod/proto?frame=w9fPVYEFto) · [lock note on Doop](https://doop.congvc.dev/c/mRAnnjvGod/proto?frame=EQ947mXy0e)
- **Pick:** on 1 January 2027 Cheese chose direction A, the switch inside the role table, and chose to hide the Guest card when Guest has no permitted action (RC-1424 reply `01a2cfa8-98cf-70d2-b72e-29e705e8cdd9`).
- **UX review:** independent PASS on v1 (RC-1424 comment `01a2ce74-4248-7b49-ae19-ea5e9fb23300`). Designer: OpenAI. Reviewer: Anthropic.

## Build requirements

These apply where the static frames differ.

1. The first row of the role card holds the switch, "Show role permissions to members and guests". Only Owner and Admin see it. The default is on.
2. On: Member and Guest see only the actions their own role allows. Off: they see no summary. Owner and Admin keep the full table and pickers in both positions.
3. A viewer with no permitted action (Guest today) sees **no card, also when the switch is on**. `guest-1440.html` and `guest-390.html` show this result. The prototype's title-only Guest card is not approved.
4. The help text must stay true when the switch is off: "When on, each person sees the actions their role allows."
5. While a save runs, the switch is unavailable and keeps the last saved value. Show "Saved. …" inline on success. On failure say whether the summary is still shown or hidden, and offer **Retry**. Offline uses the same recovery path.
6. Keep the live region mounted before the first save so screen readers announce the result. Focus stays on the switch, and returns to it after Retry.
7. Do not change settings access or permissions. Keep the product's invite role order (Member, Admin, Guest) and the Owner's row menus on Admin and Guest rows. The frames differ on both.

## Motion

| Trigger | Property | Duration | Easing | Reduced motion |
| --- | --- | --- | --- | --- |
| Save succeeds | Switch thumb position | 150 ms | ease-out | instant |
| Saving and feedback | Text and availability | 0 ms | none | same |
| Viewer or picker navigation | Screen change | 0 ms | none | same |

## Frames

The files in `frames/` are exports of the reviewed revisions, with synthetic data. `manifest.json` lists each frame ID, revision and SHA-256.

| Screen | 1440 px | 390 px |
| --- | --- | --- |
| Owner | `owner-1440.html` | `owner-390.html` |
| Admin | `admin-1440.html` | `admin-390.html` |
| Member, switch on | `member-shown-1440.html` | `member-shown-390.html` |
| Member, switch off | `member-hidden-1440.html` | `member-hidden-390.html` |
| Guest, both positions | `guest-1440.html` | `guest-390.html` |

Also: `change-role-owner.html`, `change-role-admin.html`, `invite-role.html` and `tokens.html`.

The bar at the top of a frame (for example "Sample · Owner") is a prototype control, not product UI. Links between frames work only in the Doop player. The save, failure and Retry states also run in a browser. "Simulate failed save" shows the failure path.

## Screen notes

- [Owner and Admin](screens/owner-admin.md)
- [Member and Guest](screens/member-guest.md)
- [Role pickers](screens/role-pickers.md)
