"use client";

import { createContext, useLayoutEffect, useRef, type ReactNode, type RefObject } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import type { CodeBlockVerification } from "@multica/core/api/schemas";
import { issueKeys } from "@multica/core/issues/queries";
import { Button } from "@multica/ui/components/ui/button";

export const CommentVerificationContext = createContext<{
  issueId: string;
  commentId: string;
  revision?: number;
  records: CodeBlockVerification[];
} | null>(null);

export function matchCodeVerification(
  records: CodeBlockVerification[],
  rendered: string,
  offset: number,
  code: string,
) {
  return records.find((record) =>
    rendered.startsWith(record.source, offset) &&
    (record.source.endsWith("\n") || offset + record.source.length === rendered.length) &&
    record.code.replace(/\r\n/g, "\n").replace(/\n$/, "") === code,
  );
}

const labels = {
  unchecked: "Unchecked",
  checking: "Checking…",
  read_only: "Read-only",
  writes: "Writes",
  unsafe: "Unsafe",
} as const;

export function VerificationHeader({
  record, issueId, commentId, revision, code, copy, copyRef,
}: {
  record: CodeBlockVerification;
  issueId: string;
  commentId: string;
  revision?: number;
  code: string;
  copy: ReactNode;
  copyRef: RefObject<HTMLButtonElement | null>;
}) {
  const qc = useQueryClient();
  const check = useMutation({
    mutationFn: async () => {
      if (revision !== undefined) await api.requestCodeBlockVerification(commentId, record.block_index, revision);
    },
    onSettled: () => qc.invalidateQueries({ queryKey: issueKeys.timeline(issueId) }),
  });

  const reviewed = record.reviewer_agent_id && record.reviewer_lab;
  const state = check.isPending ? "checking"
    : reviewed || record.state === "checking" ? record.state : "unchecked";
  const canCheck = revision !== undefined && (state === "unchecked" || state === "checking");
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
  const hidden = [...new Set(code.match(/[\p{Default_Ignorable_Code_Point}\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F]/gu))]
    .map((char) => "U+" + char.codePointAt(0)!.toString(16).toUpperCase().padStart(4, "0"));
  const target = [record.host && "Host " + record.host, record.user && "User " + record.user].filter(Boolean).join(" · ");
  return (
    <div className="flex flex-col gap-1 border-b border-border px-3 py-2 text-caption [overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center justify-between gap-x-3">
        <span ref={verdictRef} tabIndex={-1} role="status" className="font-medium">
          {labels[state]}{state === "unsafe" && " · Do not run this block."}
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
              {check.isError ? "Retry" : "Check"}
            </Button>
          )}
          {copy}
        </div>
      </div>
      {check.isError && state === "unchecked" && <span role="alert">Could not request a check. Try again.</span>}
      {hidden.length > 0 && <span className="font-medium">Hidden or bidirectional characters: {hidden.join(", ")}</span>}
      {target && <span className="text-muted-foreground">{target}</span>}
    </div>
  );
}

export function VerificationDetails({ record }: { record: CodeBlockVerification }) {
  if (!record.reviewer_agent_id || !record.reviewer_lab ||
    record.state === "checking" || record.state === "unchecked") return null;
  const summary = [record.reads && "Reads: " + record.reads, record.writes && "Writes: " + record.writes,
    record.network && "Network: " + record.network, record.note].filter(Boolean).join(" · ");
  return (
    <div className="px-3 py-2 text-caption text-muted-foreground [overflow-wrap:anywhere]">
      Reviewer lab: {record.reviewer_lab}{summary && " · " + summary}
    </div>
  );
}
