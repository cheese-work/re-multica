"use client";

import { useCallback, useId, useState, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, errorCode } from "@multica/core/api/errors";
import { useWorkspaceId } from "@multica/core/hooks";
import { issueKeys } from "@multica/core/issues/queries";
import type { Issue, UpdateIssueRequest } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Textarea } from "@multica/ui/components/ui/textarea";
import { GitPullRequestArrow } from "@multica/ui/icons";
import { useT } from "../../i18n";
import { useStatusLabel } from "../utils/status-label";
import type { IssueSurfaceMutationOptions } from "../surface/actions-context";

type ClosingPullRequest = { id: string; repo: string; number: number; title: string; url: string };
type Update = (updates: Partial<UpdateIssueRequest>, options?: IssueSurfaceMutationOptions) => void;
type Refusal = { status: string; prs: ClosingPullRequest[]; mode: "refused" | "waiver" | "forbidden"; notice?: "list_changed" | "unconfirmed" };

/** The open closing PRs a 422 `open_pull_requests` refusal lists, in server order (fork S5a). */
function refusedPullRequests(err: unknown): ClosingPullRequest[] | null {
  if (errorCode(err) !== "open_pull_requests") return null;
  const raw = ((err as ApiError).body as { pull_requests?: unknown }).pull_requests;
  return (Array.isArray(raw) ? raw : []).flatMap((pr: Partial<ClosingPullRequest>) =>
    typeof pr?.id === "string" ? [{ id: pr.id, repo: String(pr.repo ?? ""), number: Number(pr.number ?? 0), title: String(pr.title ?? ""), url: String(pr.url ?? "") }] : [],
  );
}

/** Keeps a refused Done inline with the server's PR list and the owner/admin
 *  waiver. Refusals, 403s and uncertain writes never move the status. */
export function useCloseGuard(issue: Issue | null, canWaive: boolean, updateField: Update): { updateField: Update; panel: ReactNode } {
  const { t } = useT("issues");
  const { t: tCommon } = useT("common");
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  const statusLabel = useStatusLabel(wsId);
  const id = useId();
  const [refusal, setRefusal] = useState<Refusal | null>(null);
  const [reason, setReason] = useState("");
  const [reasonMissing, setReasonMissing] = useState(false);
  const [pending, setPending] = useState(false);

  const update = useCallback<Update>((updates, options) => {
    const status = updates.status;
    if (status === undefined) return updateField(updates, options);
    updateField(updates, {
      ...options,
      quietError: (err) => refusedPullRequests(err) !== null || !!options?.quietError?.(err),
      onSuccess: (saved) => (setRefusal(null), options?.onSuccess?.(saved)),
      onError: (err) => {
        const prs = refusedPullRequests(err);
        if (prs) setRefusal({ status, prs, mode: "refused" });
        options?.onError?.(err);
      },
    });
  }, [updateField]);

  if (!issue || !refusal) return { updateField: update, panel: null };

  const waive = () => {
    const trimmed = reason.trim();
    setReasonMissing(!trimmed);
    if (!trimmed) return;
    setPending(true);
    updateField(
      { status: refusal.status, close_waiver: { reason: trimmed, pull_request_ids: refusal.prs.map((pr) => pr.id) } },
      {
        quietError: () => true,
        onSuccess: () => (setRefusal(null), setReason("")),
        onError: (err) => {
          const prs = refusedPullRequests(err);
          if (prs) setRefusal({ ...refusal, prs, notice: "list_changed" });
          else if (err instanceof ApiError && err.status === 403) setRefusal({ ...refusal, mode: "forbidden", notice: undefined });
          else if (err instanceof ApiError && err.status === 400) setReasonMissing(true);
          else setRefusal({ ...refusal, notice: "unconfirmed" });
        },
        onSettled: () => setPending(false),
      },
    );
  };
  // Reload before a retry or after an unconfirmed waiver; a write that already landed closes the panel instead.
  const refresh = async (then: () => void) => {
    await Promise.all([issueKeys.detail(wsId, issue.id), issueKeys.timeline(issue.id)].map((queryKey) => qc.invalidateQueries({ queryKey })));
    if (qc.getQueryData<Issue>(issueKeys.detail(wsId, issue.id))?.status === refusal.status) setRefusal(null);
    else then();
  };
  const notice = refusal.mode === "forbidden" ? t(($) => $.close_guard.forbidden) : refusal.notice && t(($) => $.close_guard[refusal.notice!]);

  const panel = (
    <section aria-labelledby={`${id}-title`} className="mt-4 rounded-md border bg-muted/40 p-3 text-body">
      <h2 id={`${id}-title`} className="font-medium text-destructive">{t(($) => $.close_guard.title)}</h2>
      <p role="status" className="mt-1">{t(($) => $.close_guard.summary, { count: refusal.prs.length, status: statusLabel(issue.status) })}</p>
      <ul className="mt-2 divide-y border-y">
        {refusal.prs.map((pr) => (
          <li key={pr.id} className="flex items-center gap-2 py-2">
            <GitPullRequestArrow aria-hidden className="size-4 shrink-0 text-pr-open dark:text-pr-open-dark" />
            <a href={/^https?:\/\//.test(pr.url) ? pr.url : undefined} target="_blank" rel="noreferrer noopener" className="min-w-0 flex-1 hover:underline">
              <span className="font-medium">{`${pr.repo}#${pr.number}`}</span>
              <span className="block truncate text-muted-foreground">{pr.title}</span>
            </a>
            <span className="text-caption text-pr-open dark:text-pr-open-dark">{t(($) => $.detail.pull_request_state_open)}</span>
          </li>
        ))}
      </ul>
      {notice ? <p role="alert" className="mt-2">{notice}</p> : null}
      {refusal.mode === "waiver" ? (
        <div className="mt-3">
          <label htmlFor={`${id}-reason`} className="block font-medium">{t(($) => $.close_guard.reason)}</label>
          <Textarea id={`${id}-reason`} className="mt-1" value={reason} maxLength={2000} aria-invalid={reasonMissing} aria-describedby={`${id}-hint`} onChange={(e) => setReason(e.target.value)} />
          <p id={`${id}-hint`} className="mt-1 text-caption text-muted-foreground">
            {reasonMissing ? <span className="block text-destructive">{t(($) => $.close_guard.reason_required)}</span> : null}
            {t(($) => $.close_guard.reason_hint)}
          </p>
          <div className="mt-3 flex flex-wrap gap-2">
            <Button size="lg" variant="outline" onClick={() => setRefusal({ ...refusal, mode: "refused", notice: undefined })}>{tCommon(($) => $.cancel)}</Button>
            <Button size="lg" disabled={pending || refusal.notice === "unconfirmed"} onClick={waive}>{t(($) => $.close_guard.waive)}</Button>
            {refusal.notice === "unconfirmed" && <Button size="lg" variant="outline" onClick={() => void refresh(() => setRefusal({ ...refusal, notice: undefined }))}>{t(($) => $.close_guard.check_activity)}</Button>}
          </div>
        </div>
      ) : (
        <div className="mt-3 flex flex-wrap gap-2">
          <Button size="lg" onClick={() => void refresh(() => update({ status: refusal.status }))}>{t(($) => $.close_guard.retry)}</Button>
          <Button size="lg" variant="outline" onClick={() => setRefusal(null)}>{t(($) => $.close_guard.keep_open)}</Button>
          {canWaive && refusal.mode === "refused" && <Button size="lg" variant="ghost" onClick={() => setRefusal({ ...refusal, mode: "waiver" })}>{t(($) => $.close_guard.review_waiver)}</Button>}
        </div>
      )}
    </section>
  );
  return { updateField: update, panel };
}
