"use client";

import { useIssueStatuses } from "@multica/core/issue-statuses/hooks";
import { formatDateOnly } from "@multica/core/issues/date";
import { useActorName } from "@multica/core/workspace/hooks";
import { StatusIcon } from "../../issues/components/status-icon";
import { PriorityIcon } from "../../issues/components/priority-icon";
import type { InboxItem, InboxItemType, IssueStatus, IssuePriority } from "@multica/core/types";
import { getInboxDisplayTitle, getQuickCreateOutcomeDetail } from "./inbox-display";
import { useLocale, useT } from "../../i18n";
import { useStatusLabel } from "../../issues/utils/status-label";
import { priorityLabel } from "../../issues/utils/priority-label";

// i18next returns the complete typed label dictionary for the current locale.
export function useTypeLabels(): Record<InboxItemType, string> {
  const { t } = useT("inbox");
  return t(($) => $.types, { returnObjects: true });
}

// The label sits in a one-line, ellipsis-truncated row. Keep it plain inline
// content with the icon flowing in the text: an `inline-flex` wrapper is a
// single atomic box, and when it does not fit the browser hides the whole box
// behind the ellipsis, leaving only "Name …" on the row. (MUL-9407)
const INLINE_ICON_CLASS = "inline-block h-3 w-3 align-[-0.125em]";

export function InboxDetailLabel({ item }: { item: InboxItem }) {
  const { t } = useT("inbox");
  const { t: tIssues } = useT("issues");
  const locale = useLocale();
  const typeLabels = useTypeLabels();
  const { getActorName } = useActorName();
  // Inbox is a cross-workspace surface, so the catalog is read per item's own
  // workspace rather than from the route. (MUL-6243)
  const { categoryOf, colorOf, iconOf } = useIssueStatuses(item.workspace_id);
  const statusLabelOf = useStatusLabel(item.workspace_id);
  const details = item.details ?? {};

  switch (item.type) {
    case "autopilot_report":
      return <span>{getInboxDisplayTitle(item)}</span>;
    case "status_changed": {
      if (!details.to) return <span>{typeLabels[item.type]}</span>;
      return (
        <span>
          {t(($) => $.labels.set_status_to)}{" "}
          <StatusIcon
            status={details.to as IssueStatus}
            category={categoryOf(details.to)}
            color={colorOf(details.to)}
            icon={iconOf(details.to)}
            className={INLINE_ICON_CLASS}
          />{" "}
          {statusLabelOf(details.to)}
        </span>
      );
    }
    case "priority_changed": {
      if (!details.to) return <span>{typeLabels[item.type]}</span>;
      const label = priorityLabel(details.to, tIssues);
      return (
        <span>
          {t(($) => $.labels.set_priority_to)}{" "}
          <PriorityIcon priority={details.to as IssuePriority} className={INLINE_ICON_CLASS} />{" "}
          {label}
        </span>
      );
    }
    case "unassigned":
      return <span>{t(($) => $.labels.removed_assignee)}</span>;
    case "issue_assigned":
    case "assignee_changed": {
      if (details.new_assignee_id) {
        return <span>{t(($) => $.labels.assigned_to, { name: getActorName(details.new_assignee_type ?? "member", details.new_assignee_id) })}</span>;
      }
      return <span>{typeLabels[item.type]}</span>;
    }
    case "start_date_changed": {
      if (details.to) return <span>{t(($) => $.labels.set_start_date_to, { date: formatDateOnly(details.to, { month: "short", day: "numeric" }, locale) })}</span>;
      return <span>{t(($) => $.labels.removed_start_date)}</span>;
    }
    case "due_date_changed": {
      if (details.to) return <span>{t(($) => $.labels.set_due_date_to, { date: formatDateOnly(details.to, { month: "short", day: "numeric" }, locale) })}</span>;
      return <span>{t(($) => $.labels.removed_due_date)}</span>;
    }
    case "agent_question": {
      if (!details.question_title) return <span>{typeLabels[item.type]}</span>;
      const extra = Number(details.question_count) - 1;
      return <span>{details.question_title}{extra > 0 ? ` +${extra}` : ""}{details.question_recommendation ? ` · ${t(($) => $.labels.question_suggested, { option: details.question_recommendation })}` : ""}</span>;
    }
    case "new_comment": {
      if (item.body) return <span>{item.body}</span>;
      return <span>{typeLabels[item.type]}</span>;
    }
    case "reaction_added": {
      const emoji = details.emoji;
      if (emoji) return <span>{t(($) => $.labels.reacted_to_comment, { emoji })}</span>;
      return <span>{typeLabels[item.type]}</span>;
    }
    case "quick_create_done": {
      const identifier = details.identifier;
      if (identifier) return <span>{t(($) => $.labels.created_with_agent, { identifier })}</span>;
      return <span>{typeLabels[item.type]}</span>;
    }
    // The stored detail is the runtime's raw error (stderr,
    // colour codes, config warnings), which reads as noise in a row. The row
    // says what happened; the detail pane keeps the error under "Technical details".
    case "quick_create_failed":
      return <span>{typeLabels[item.type]}</span>;
    case "quick_create_unconfirmed": {
      // Deliberately no "Failed:" framing: the outcome is unknown, so the
      // detail is shown as-is.
      const detail = getQuickCreateOutcomeDetail(item);
      if (detail) return <span>{detail}</span>;
      return <span>{typeLabels[item.type]}</span>;
    }
    case "autopilot_quota_exceeded":
      return (
        <span>
          {details.autopilot_title
            ? t(($) => $.labels.autopilot_quota_not_run, { title: details.autopilot_title })
            : t(($) => $.labels.autopilot_quota_blocked)}
        </span>
      );
    case "app_tool_calls_quota_exceeded":
      return <span>{t(($) => $.labels.app_tool_calls_quota_blocked)}</span>;
    case "storage_quota_exceeded":
      return <span>{t(($) => $.labels.storage_quota_blocked)}</span>;
    case "run_verification_required":
    case "run_verification_expired": {
      // Without an issue the title already says what it is; this says whose run.
      if (!item.issue_id && item.actor_id) return <span>{getActorName("agent", item.actor_id)}</span>;
      return <span>{typeLabels[item.type]}</span>;
    }
    // The title already says what it is; this says whose instructions.
    case "instruction_change_requested":
      return <span>{getActorName("agent", details.agent_id ?? "")}</span>;
    case "children_done": {
      // The stage arrives as a JSON number; details are typed as strings.
      const stage = details.stage != null ? String(details.stage) : "";
      if (stage) return <span>{t(($) => $.labels.children_done_stage, { stage })}</span>;
      if (details.timing === "delivered") {
        const undelivered = Number(details.undelivered) || 0;
        return (
          <span>
            {undelivered > 0
              ? t(($) => $.labels.children_stopped, { undelivered })
              : t(($) => $.labels.children_delivered)}
          </span>
        );
      }
      return <span>{typeLabels[item.type]}</span>;
    }
    case "issue_subscribed":
    case "issue_snoozed":
    case "issue_created":
    case "mentioned":
    case "doc_comment":
    case "doc_mentioned":
    case "review_requested":
    case "task_completed":
    case "task_failed":
    case "agent_blocked":
    case "agent_completed":
    case "autopilot_paused":
    case "managed_github_revocation_failed":
    case "config_approval_requested":
    case "agent_cache_alarm":
    case "account_security":
    case "stuck_work_digest":
    case "runtime_queue_notice":
    case "scheduled_autopilot_failed":
    case "read_volume_alert":
    case "blockers_done":
    case "project_owner_joined":
    case "app_action_requested":
    case "question_follow_up":
    case "app_action_reminder":
    case "app_connect_requested":
    case "app_action_result":
      return <span>{typeLabels[item.type]}</span>;
    default: {
      // A new inbox type must explicitly choose a detail or a generic label.
      const unhandled: never = item.type;
      return <span>{unhandled}</span>;
    }
  }
}
