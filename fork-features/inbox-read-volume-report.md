### inbox-read-volume-report · Explain anomalous read volume in Inbox

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The existing notice leaves workspace totals, triggering sign-in, and affected API groups unexplained.
- **Reproduce:** Trigger a read-volume alert in a test workspace, then open it as a workspace owner in Inbox.
- **Retire when:** Upstream ships a workspace-scoped report with equivalent credential recovery and access checks.
- **Rollback:** Revert the report change. Alerts keep their plain-text body.
- **Upstream checked:** 7198ca2fe23629d49b9df8bff46ed95365f1a66a 2027-01-02; nearest: none (searched: anomalous read volume, read_volume_alert, inbox read alert); lacks: the Inbox report and route breakdown.
