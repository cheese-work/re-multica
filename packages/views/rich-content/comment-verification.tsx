"use client";

import { createContext, useLayoutEffect, useRef, type ReactNode, type RefObject } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import type { CodeBlockVerification } from "@multica/core/api/schemas";
import { issueKeys } from "@multica/core/issues/queries";
import { useT } from "../i18n";
import { Button } from "@multica/ui/components/ui/button";

export const CommentVerificationContext = createContext<{
  issueId: string;
  commentId: string;
  revision?: number;
  records: CodeBlockVerification[];
} | null>(null);

export function matchCodeVerification(
  records: CodeBlockVerification[],
  offset: number,
  source: string,
  code: string,
) {
  const matches = records.filter((record) => record.block_offset === offset);
  const [record] = matches;
  return matches.length === 1 && record?.source === source &&
    record.code.replace(/\r\n/g, "\n").replace(/\n$/, "") === code.replace(/\r\n/g, "\n")
    ? record : undefined;
}

export function VerificationHeader({
  record, issueId, commentId, revision, code, copy, copyRef,
}: {
  record?: CodeBlockVerification;
  issueId: string;
  commentId: string;
  revision?: number;
  code: string;
  copy: ReactNode;
  copyRef: RefObject<HTMLButtonElement | null>;
}) {
  const { t } = useT("editor");
  const qc = useQueryClient();
  const check = useMutation({
    mutationFn: async () => {
      if (record && revision !== undefined) await api.requestCodeBlockVerification(commentId, record.block_index, revision);
    },
    onSettled: () => qc.invalidateQueries({ queryKey: issueKeys.timeline(issueId) }),
  });

  const reviewed = record?.reviewer_agent_id && record.reviewer_lab;
  const state = check.isPending || record?.state === "waiting" ? "checking"
    : record && (reviewed || record.state === "checking") ? record.state : "unchecked";
  const canCheck = record !== undefined && revision !== undefined && (state === "unchecked" || state === "checking");
  const checkFocused = useRef(false);
  const verdictRef = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    if (canCheck || !checkFocused.current) return;
    checkFocused.current = false;
    (state === "read_only" ? copyRef.current : verdictRef.current)?.focus();
  }, [canCheck, copyRef, state]);

  // Tab and line breaks are ordinary shell whitespace. Format characters,
  // variation selectors and other controls can hide or reorder visible text.
  // eslint-disable-next-line no-control-regex -- the warning explicitly detects control characters
  const hidden = [...new Set([code, record?.host, record?.user].join("\n").match(/[\p{Default_Ignorable_Code_Point}\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F]/gu))]
    .map((char) => "U+" + char.codePointAt(0)!.toString(16).toUpperCase().padStart(4, "0"));
  const target = [record?.host && t(($) => $.code_verification.host) + " " + record.host, record?.user && t(($) => $.code_verification.user) + " " + record.user].filter(Boolean).join(" · ");
  return (
    <div className="flex flex-col gap-1 border-b border-border px-3 py-2 text-caption [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-x-3">
        <span ref={verdictRef} tabIndex={-1} role="status" className="font-medium">
          {t(($) => $.code_verification[state])}{state === "unsafe" && " · " + t(($) => $.code_verification.do_not_run)}
        </span>
        <div className="flex items-center gap-2">
          {canCheck && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-11"
              aria-disabled={state === "checking"}
              onFocus={() => { checkFocused.current = true; }}
              onBlur={() => { checkFocused.current = false; }}
              onClick={() => { if (state === "unchecked") check.mutate(); }}
            >
              {t(($) => state === "checking" ? $.code_verification.checking : check.isError ? $.code_verification.retry : $.code_verification.check)}
            </Button>
          )}
          {copy}
        </div>
      </div>
      {check.isError && state === "unchecked" && <span role="alert">{t(($) => $.code_verification.request_failed)}</span>}
      {state === "checking" && <span>{t(($) => $.code_verification.waiting)}</span>}
      {hidden.length > 0 && (
        <div className="font-medium">
          {t(($) => $.code_verification.hidden_characters)}{": "}{hidden.join(", ")}
          <div>{t(($) => $.code_verification.inspect_raw)}</div>
        </div>
      )}
      {target && <span className="text-muted-foreground">{target}</span>}
    </div>
  );
}

export function VerificationDetails({ record }: { record: CodeBlockVerification }) {
  const { t } = useT("editor");
  if (!record.reviewer_agent_id || !record.reviewer_lab ||
    record.state === "checking" || record.state === "waiting" || record.state === "unchecked") return null;
  const summary = [record.reads && t(($) => $.code_verification.reads) + ": " + record.reads, record.writes && t(($) => $.code_verification.writes_summary) + ": " + record.writes,
    record.network && t(($) => $.code_verification.network) + ": " + record.network, record.note].filter(Boolean).join(" · ");
  return (
    <div className="px-3 py-2 text-caption text-muted-foreground [overflow-wrap:anywhere]">
      {record.reviewer_name ? `${t(($) => $.code_verification.reviewer)}: ${record.reviewer_name} · ${record.reviewer_lab}` : `${t(($) => $.code_verification.reviewer_lab)}: ${record.reviewer_lab}`}{summary && " · " + summary}
    </div>
  );
}
