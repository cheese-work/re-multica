### push-subscriptions · Store browser push subscriptions

- **Status:** retired
- **Verdict:** public
- **PR:** #177
- **Gap:** Upstream cannot store a browser push subscription, so the installed web app cannot be notified.
- **Reproduce:** At the pin, `GET /api/push/config` returns 404 and `server/internal/handler/push_test.go` fails to build.
- **Scope:** `server/internal/handler/push.go`, the `/api/push` routes and migrations 990016 to 990019. Nothing is sent yet, and the routes are inert until the three VAPID settings are set.
- **Retire when:** Upstream delivers Web Push to the installed web app.
- **Rollback:** Revert the PR, then run migrations 990019 down to 990016 down.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: https://github.com/multica-ai/multica/issues/7360; lacks: Web Push for the web app; the request is still open
- **Upstream replacement:** v0.18.0 registers and sends browser notifications through `POST /api/me/browser-push` and the web service worker. Browsers register with this endpoint using the upstream Web Push configuration. The legacy subscriptions table and migrations remain available for binary rollback and account deletion.
