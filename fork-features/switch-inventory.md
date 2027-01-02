### switch-inventory · Inventory of default-off switches

- **Status:** delivered
- **Verdict:** public
- **PR:** #887
- **Gap:** Operators have to inspect server configuration, workspace settings, and each daemon to identify features awaiting rollout.
- **Reproduce:** Add a default-off switch without describing its owner and rollout conditions. The inventory check refuses the unclassified read.
- **Retire when:** Upstream provides a read-only, owner-scoped inventory with rollout metadata and checks that the registry covers new switches.
- **Rollback:** Revert the pull request. Existing switch settings and daemon registration remain compatible.
- **Paths:** server/internal/featureflags, server/internal/handler, server/internal/daemon.
- **Upstream checked:** 7198ca2fe23629d49b9df8bff46ed95365f1a66a 2027-01-02; nearest: https://github.com/multica-ai/multica/pull/11264; lacks: workspace and daemon switch inventory with ownership and rollout metadata.
