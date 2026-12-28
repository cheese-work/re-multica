### explicit-test-database-url · Require database test opt-in

- **Status:** delivered
- **Verdict:** public
- **PR:** #254
- **Gap:** Database test setup falls back to a shared localhost database when DATABASE_URL is missing.
- **Reproduce:** Unset DATABASE_URL and run a database-backed Go suite while the default database is reachable.
- **Retire when:** Upstream requires an explicit database URL before database-backed test setup connects.
- **Rollback:** Revert the helper and its test setup callers together.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: DATABASE_URL unset, DATABASE_URL testutil); lacks: a shared explicit-URL guard in database test setup
