### runtime-host-probes · Record daemon host utilization

- **Status:** delivered
- **Verdict:** public
- **PR:** #630
- **Gap:** The daemon reports Linux CPU time and basic host gauges but does not sample graphics devices.
- **Reproduce:** Enable `MULTICA_RESOURCE_METRICS` and run a daemon heartbeat on a Linux or macOS host. Linux and macOS report interval CPU utilization. macOS also reports host RAM. When `nvidia-smi` is installed and readable, the daemon also reports GPU utilization, used and total VRAM, and the hottest reported temperature.
- **Retire when:** Upstream reports equivalent gauges through the existing host sampling loop.
- **Rollback:** Run the previous daemon binary. Existing consumers can keep reading the older resource gauges.
- **Upstream checked:** 3009ae3b98dad7ff03bd28091f0e7b80029b1476 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/14202; lacks: common host utilization and GPU probes
