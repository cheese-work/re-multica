### prompt-cache-alarm · Notify the owner when an agent loses prompt cache hits

- **Status:** delivered
- **Verdict:** public
- **PR:** #229
- **Gap:** Upstream cache dashboards do not notify an agent owner about a sustained daily cache-hit drop.
- **Reproduce:** Run TestCacheAlarmReplay18To25Dec in server/internal/service/cache_alarm_test.go; a qualifying drop emits one inbox message, not one per day.
- **Scope:** server/internal/service/cache_alarm.go and the prompt_cache_alarm scheduler job judge the previous ICT day at 01:00 UTC. Below 70% cache reads with at least 5M input tokens creates one message per drop; a qualifying recovered day clears it. metric_point stores the open drop; owner/admin visibility prevents those agent-scoped records from leaking through dashboard metrics. No model call or new migration.
- **Retire when:** Upstream sends equivalent daily, deduplicated, access-controlled cache-hit drop notifications.
- **Rollback:** Remove the scheduled job registration or revert the PR; existing inbox history stays readable.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/12609 (cache dashboard); lacks: Upstream cache dashboards do not notify an agent owner about a sustained daily cache-hit drop.
