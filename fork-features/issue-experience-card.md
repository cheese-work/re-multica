### issue-experience-card · Store experience cards on issues

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Issues have no typed place to save a lesson and no opt-in card requirement for agent closures. The validator lives in `server/internal/experiencecard`.
- **Reproduce:** Use a task token to close a working issue with no structured evidence. The issue reaches done.
- **Retire when:** Upstream stores a typed experience card per issue and has a workspace-level, agent-only close requirement.
- **Rollback:** Disable the close setting and leave saved cards readable.
- **Upstream checked:** 394e6357c370366103cc6766943c1355532644f7 2027-01-01; nearest: none (searched: experience card); lacks: typed issue experience cards and an optional agent close gate.
