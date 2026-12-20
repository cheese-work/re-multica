import { readFileSync } from "node:fs";

/**
 * Build-time values from scripts/fork-changelog.mjs output, for next.config `env`.
 * Inlining them means a standalone server or Docker image reads no file at runtime.
 */
export function forkBuildEnv(file: string): { FORK_CHANGELOG: string; FORK_BUILD: string } {
  try {
    const text = readFileSync(file, "utf8");
    const log = JSON.parse(text);
    if (log?.schema === 1 && log.head?.version && log.head?.sha) {
      return { FORK_CHANGELOG: text, FORK_BUILD: `${log.head.version} · ${String(log.head.sha).slice(0, 7)}` };
    }
  } catch {
    // Missing or unreadable: the build simply has no fork changelog.
  }
  return { FORK_CHANGELOG: "", FORK_BUILD: "" };
}
