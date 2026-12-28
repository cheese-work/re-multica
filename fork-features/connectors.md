### connectors · Read-only data connectors and guarded public-data apps

- **Status:** delivered
- **Verdict:** public
- **PR:** #219
- **Gap:** Upstream Connected Apps does not provide the fork’s passive Sub2API quota/usage connector or Actor-specific Apify data gateway.
- **Reproduce:** Run the connector schema, freshness, credential and redirect tests plus TestApifyPublishedActorRoundTrip in server/internal/connectedapps.
- **Scope:** server/internal/connectedapps/connector.go and sub2api.go provide bounded GET-only queries, schema and credential checks, stored daily metric points and explicit unavailable readings. PR #234 permits connectors with an Apps secret and feature flag without Composio; PR #253 adds team-only Apify with Actor/input/output limits and account-bound dataset capabilities. PR #232 restricts connector metric visibility; PR #318 distinguishes unavailable quota windows. Apps configuration and account permissions remain required.
- **Retire when:** Upstream provides equivalent read-only, bounded connectors and guarded public-data app access.
- **Rollback:** Disable the connector settings or disconnect its account; revert the associated PRs for complete removal.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: none (searched: connector, Sub2API, Apify); lacks: Upstream Connected Apps does not provide the fork’s passive Sub2API quota/usage connector or Actor-specific Apify data gateway.
