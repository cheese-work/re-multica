### fork-environment-docs · Keep fork environment additions beside fork runtime documentation

- **Status:** delivered
- **Verdict:** public
- **PR:** #321
- **Gap:** Editing shared upstream environment-variable tables for fork-only settings creates avoidable merge conflicts.
- **Reproduce:** Compare apps/docs/content/docs/environment-variables*.mdx with upstream; fork rows and overrides used to edit seven shared tables.
- **Scope:** Move all fifteen fork rows/overrides verbatim in each of seven languages to the existing fork-runtimes pages, with one localized note from each shared page stating that the linked fork values override shared defaults. The upstream rows stay intact; fork overrides are documented on the linked page. Eight existing entries with merged code change from planned to delivered; add connector, burn-governor and cache-alarm entries. No runtime or test changes.
- **Retire when:** Upstream ships the settings or the fork no longer carries them.
- **Rollback:** Revert this documentation-only PR.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: none (searched: fork environment variables, fork-runtimes); lacks: documentation for this fork’s settings.
