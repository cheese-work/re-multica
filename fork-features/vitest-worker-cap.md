### vitest-worker-cap · A vitest run cannot fill a large host

- **Status:** delivered
- **Verdict:** public
- **PR:** #237
- **Gap:** vitest starts one worker per CPU thread minus one. On a host with many threads, one run of the `vmThreads` suite takes tens of GB of memory.
- **Reproduce:** At the pin `scripts/vitest-worker-cap.test.mjs` fails: no vitest config sets `maxWorkers`.
- **Scope:** `maxWorkers` in each workspace `vitest.config.ts` and `scripts/vitest-worker-cap.test.mjs`.
- **Retire when:** Upstream caps the default worker count in every vitest config.
- **Rollback:** Revert the PR.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: maxWorkers, vitest); lacks: any worker cap
