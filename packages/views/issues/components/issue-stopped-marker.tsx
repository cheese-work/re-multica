import type { Issue, Label } from "@multica/core/types";
import { LabelChip } from "../../labels/label-chip";

// Keep in step with StoppedIssueLabel in server/internal/service/stopped_issue.go.
const STOPPED_ISSUE_LABEL = "Stopped (auto)";

/** The labels a card or row lists: the stopped mark has its own place. */
export function withoutStoppedMark(labels: Label[] = []): Label[] {
  return labels.filter((label) => label.name !== STOPPED_ISSUE_LABEL);
}

/** Shown beside the other state markers, whatever the Labels card property says. */
export function IssueStoppedMarker({ issue }: { issue: Pick<Issue, "labels"> }) {
  const mark = issue.labels?.find((label) => label.name === STOPPED_ISSUE_LABEL);
  return mark ? <LabelChip label={mark} /> : null;
}
