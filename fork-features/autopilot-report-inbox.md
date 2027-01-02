### autopilot-report-inbox · Deliver scheduled autopilot reports to subscribers

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Subscribers of a run-only autopilot have no inbox delivery for its reports. Ordinary comment delivery depends on issue follows and notification preferences.
- **Reproduce:** Subscribe to a scheduled run-only autopilot that posts an issue comment, mute comment notifications, then inspect the inbox after a successful run.
- **Retire when:** Upstream delivers one inbox item linking to the report for each eligible autopilot subscriber, including with comment notifications muted.
- **Rollback:** Clear the autopilot's subscribers to stop report delivery, or revert the change. No migration or backfill.
- **Upstream checked:** 17d5a6c3ee0fe2e94914dfb82c2e335e510fedcc 2027-01-02; nearest: none (searched: autopilot run-only subscriber inbox); lacks: inbox delivery to subscribers of successful scheduled run-only reports.
