# Sandbox visibility

RC-719 / v1.1 / A selected; B archived

| Trigger | Property | Duration | Easing | Reduced motion |
| --- | --- | --- | --- | --- |
| Row hover | Background | 100 ms | Ease out | Instant fill |
| Keyboard focus | Outline | 0 ms | None | Instant outline |
| Report received | Text and SVG | 0 ms | None | Immediate replacement |
| Report lost | Unknown and reason | 0 ms | None | Immediate replacement |
| Expand run | Chevron rotation | 150 ms | UI out | Instant open |
| Show run facts | Opacity | 150 ms | UI out | Show immediately |
| Open transcript details | Visibility | 0 ms | None | Show immediately |
| Preview navigation | Frame swap | 0 ms | None | Instant swap |

Never animate a launch record in response to a machine update. Keep focus on the current row.
