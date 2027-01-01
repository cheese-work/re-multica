### android-device-environments · Group Android emulator listeners in the issue sidebar

- **Status:** delivered
- **Verdict:** public
- **PR:** #745
- **Gap:** The Environments sidebar can show a row for each TCP listener of a single Android emulator.
- **Reproduce:** Run an Android AVD from an issue workspace and inspect Environments after two detector scans.
- **Scope:** Android AVD detection in `server/internal/daemon/localenv/detect.go`.
- **Retire when:** Upstream groups a running Android emulator into one environment with its AVD name and ignores its network simulator helper.
- **Rollback:** Revert the PR to restore listener-based detection.
- **Upstream checked:** 394e6357c370366103cc6766943c1355532644f7 2027-01-01; nearest: https://github.com/multica-ai/multica/pull/10985; lacks: Android emulator grouping and AVD labels
