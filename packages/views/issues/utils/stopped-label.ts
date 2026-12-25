import type { Label } from "@multica/core/types";

// Keep in step with StoppedIssueLabel in server/internal/service/stopped_issue.go.
export const STOPPED_ISSUE_LABEL = "Stopped (auto)";

/**
 * Labels a board card or list row shows. The stopped mark comes first and stays
 * visible while the Labels card property is off.
 */
export function boardLabels(labels: Label[], showAll: boolean): Label[] {
  const stopped = labels.filter((label) => label.name === STOPPED_ISSUE_LABEL);
  if (!showAll) return stopped;
  return [...stopped, ...labels.filter((label) => label.name !== STOPPED_ISSUE_LABEL)];
}
