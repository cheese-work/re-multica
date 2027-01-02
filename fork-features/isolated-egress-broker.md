### isolated-egress-broker · Keep isolated-run model credentials on the host

- **Status:** delivered
- **Verdict:** private-config
- **PR:** #527
- **Gap:** Ordinary provider sessions use host credentials. An isolated launch needs a task-specific egress socket to call a model with credentials held outside the run.
- **Scope:** `server/internal/daemon/egress` owns the private Linux listener, model routing, GitHub REST routing and launch cancellation. The host caller supplies the approved HTTPS origin and credentials. Build `server/cmd/egress-gh` as `gh` for scoped repository and pull request operations over the run socket.
- **Reproduce:** Run `cd server && go test -race ./internal/daemon/egress` against the synthetic TLS gateway and inspect the per-launch socket lifecycle.
- **Retire when:** Upstream offers task-scoped credential egress with independently verified run isolation and equivalent destination policy.
- **Rollback:** Stop admitting isolated launches and cancel their listeners. Revert this package when the host caller no longer references it.
- **Upstream checked:** f1decae6d078061f91ef6b96245836139eb16ff7 2026-12-29; nearest: none (searched: egress credential broker, runtime sandbox and daemon egress); lacks: a per-launch credential broker.
