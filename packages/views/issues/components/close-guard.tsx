"use client";

import { useCallback, useId, useRef, useState, type ReactNode } from "react";
import { toast } from "sonner";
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
  const raw = errorCode(err) === "open_pull_requests" ? ((err as ApiError).body as { pull_requests?: unknown }).pull_requests : null;
  return raw === null ? null : (Array.isArray(raw) ? raw : []).flatMap((pr: Partial<ClosingPullRequest>) =>
    typeof pr?.id === "string" ? [{ id: pr.id, repo: String(pr.repo ?? ""), number: Number(pr.number ?? 0), title: String(pr.title ?? ""), url: String(pr.url ?? "") }] : []);
}

/** Keeps a refused Done inline with the server's PR list and the owner/admin
 *  waiver. Refusals, 403s and uncertain writes never move the status. */
export function useCloseGuard(issue: Issue | null, canWaive: boolean, updateField: Update): { updateField: Update; panel: ReactNode } {
  const { t } = useT("issues");
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  const statusLabel = useStatusLabel(wsId);
  const id = useId();
  const [refusal, setRefusal] = useState<Refusal | null>(null);
  const [reason, setReason] = useState("");
  const [reasonMissing, setReasonMissing] = useState(false);
  const [pending, setPending] = useState(false);
  // A newer write, Keep open or Cancel retires the generation in flight; `busy` blocks double clicks.
  const gen = useRef(0);
  const busy = useRef(false);
  const claim = useCallback((lock: boolean) => {
    const mine = ++gen.current, live = () => gen.current === mine;
    busy.current = lock;
    setPending(lock);
    return { live, done: () => void (live() && ((busy.current = false), setPending(false))) };
  }, []);
  // Status writes and waivers; a 403 hides the waiver for good, an unknown waiver failure needs Check activity.
  const send = useCallback((updates: Partial<UpdateIssueRequest>, op: ReturnType<typeof claim>, options?: IssueSurfaceMutationOptions) => {
    const status = updates.status!, waiver = !!updates.close_waiver;
    updateField(updates, {
      ...options,
      quietError: (err) => waiver || refusedPullRequests(err) !== null || !!options?.quietError?.(err),
      onSuccess: (saved) => (op.live() && (setRefusal(null), setReason("")), options?.onSuccess?.(saved)),
      onError: (err) => {
        const prs = refusedPullRequests(err), code = err instanceof ApiError ? err.status : 0;
        if (op.live() && waiver && code === 400) setReasonMissing(true);
        else if (op.live() && (prs || waiver)) setRefusal((r) => ({ status, prs: prs ?? r?.prs ?? [],
          mode: code === 403 || r?.mode === "forbidden" ? "forbidden" : waiver ? "waiver" : "refused",
          notice: !waiver || code === 403 ? undefined : prs ? "list_changed" : "unconfirmed" }));
        options?.onError?.(err);
      },
      onSettled: () => (op.done(), options?.onSettled?.()),
    });
  }, [updateField]);
  const update = useCallback<Update>((updates, options) => (updates.status === undefined ? updateField(updates, options) : send(updates, claim(false), options)), [updateField, send, claim]);
  if (!issue || !refusal) return { updateField: update, panel: null };

  const waive = () => {
    const trimmed = reason.trim();
    setReasonMissing(!trimmed);
    if (trimmed && !busy.current) send({ status: refusal.status, close_waiver: { reason: trimmed, pull_request_ids: refusal.prs.map((pr) => pr.id) } }, claim(true));
  };
  // Reload first; without a fresh read (error, offline) stop, and a write that already landed closes the panel.
  const refresh = async (then: (op: ReturnType<typeof claim>) => void) => {
    if (busy.current) return;
    const op = claim(true), since = Date.now(), detail = issueKeys.detail(wsId, issue.id);
    await Promise.all([detail, issueKeys.timeline(issue.id)].map((queryKey) => qc.refetchQueries({ queryKey })));
    if (!op.live()) return;
    if ((qc.getQueryState(detail)?.dataUpdatedAt ?? 0) < since) return (op.done(), void toast.error(t(($) => $.detail.update_failed)));
    if (qc.getQueryData<Issue>(detail)?.status === refusal.status) return (op.done(), setRefusal(null));
    then(op);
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
          <Textarea id={`${id}-reason`} className="mt-1" value={reason} maxLength={2000} aria-invalid={reasonMissing} aria-describedby={`${id}-error ${id}-hint`} onChange={(e) => setReason(e.target.value)} />
          {reasonMissing && <p id={`${id}-error`} className="mt-1 text-caption text-destructive">{t(($) => $.close_guard.reason_required)}</p>}
          <p id={`${id}-hint`} className="mt-1 text-caption text-muted-foreground">{t(($) => $.close_guard.reason_hint)}</p>
          <div className="mt-3 flex flex-wrap gap-2">
            <Button size="lg" variant="outline" onClick={() => (claim(false), setRefusal({ ...refusal, mode: "refused", notice: undefined }))}>{t(($) => $.batch.cancel)}</Button>
            <Button size="lg" disabled={pending || refusal.notice === "unconfirmed"} onClick={waive}>{t(($) => $.close_guard.waive)}</Button>
            {refusal.notice === "unconfirmed" && <Button size="lg" variant="outline" disabled={pending} onClick={() => void refresh((op) => (op.done(), setRefusal({ ...refusal, notice: undefined })))}>{t(($) => $.close_guard.check_activity)}</Button>}
          </div>
        </div>
      ) : (
        <div className="mt-3 flex flex-wrap gap-2">
          <Button size="lg" disabled={pending} onClick={() => void refresh((op) => send({ status: refusal.status }, op))}>{t(($) => $.close_guard.retry)}</Button>
          <Button size="lg" variant="outline" onClick={() => (claim(false), setRefusal(null))}>{t(($) => $.close_guard.keep_open)}</Button>
          {canWaive && refusal.mode === "refused" && <Button size="lg" variant="ghost" disabled={pending} onClick={() => setRefusal({ ...refusal, mode: "waiver" })}>{t(($) => $.close_guard.review_waiver)}</Button>}
        </div>
      )}
    </section>
  );
  return { updateField: update, panel };
}
