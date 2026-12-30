"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, errorCode, getApi, PasskeyCeremonySchema } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { Button } from "@multica/ui/components/ui/button";
import { KeyRound } from "@multica/ui/icons";
import { copyText } from "@multica/ui/lib/clipboard";
import { useRef, useState } from "react";
import { z } from "zod";
import { useT } from "../i18n";
import { GitHubIcon } from "../onboarding/components/brand-icons";
import { getPasskey, passkeysUsable } from "./passkey";

const profile = z.object({
  description: z.string(),
  conversation_starters: z.array(z.object({ label: z.string(), prompt: z.string() })),
});
const repo = z.object({
  url: z.string().min(1),
  description: z.string().optional(),
  sparse_paths: z.array(z.string()).nullable().optional(),
});
const cardState = z.object({
  status: z.enum(["pending", "applied", "declined", "expired", "stale"]),
  can_decide: z.boolean().optional(),
  target_name: z.string().optional(),
  applied_at: z.string().optional(),
  continuation: z.object({ state: z.string() }).optional(),
});

type ApprovalCopy = typeof import("../locales/en/auth.json")["config_approval"];

const renderers = {
  "agent.profile.update.v1": {
    title: "profile", applied: "profile_applied",
    schema: z.object({ before: profile, after: profile }),
    render: (raw: unknown, copy: ApprovalCopy) => {
      const parsed = renderers["agent.profile.update.v1"].schema.safeParse(raw);
      return parsed.success && (
        <div className="grid min-w-0 gap-3 sm:grid-cols-2">
          <ProfilePreview label={copy.before} value={parsed.data.before} copy={copy} />
          <ProfilePreview label={copy.after} value={parsed.data.after} copy={copy} />
        </div>
      );
    },
  },
  "workspace.repo.add.v1": {
    title: "repo", applied: "repo_applied",
    schema: z.tuple([repo]),
    render: (raw: unknown, copy: ApprovalCopy) => {
      const parsed = renderers["workspace.repo.add.v1"].schema.safeParse(raw);
      if (!parsed.success) return false;
      const [value] = parsed.data;
      return (
        <div className="space-y-1">
          {/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+$/i.test(value.url) ? (
            <a href={value.url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-2 underline">
              <GitHubIcon className="size-4 shrink-0" aria-hidden />
              <span className="break-all">{value.url}</span>
            </a>
          ) : <p className="break-all">{value.url}</p>}
          {value.description && <p className="break-words">{value.description}</p>}
          {!!value.sparse_paths?.length && <p className="break-words">{copy.sparse}: {value.sparse_paths.join(", ")}</p>}
        </div>
      );
    },
  },
} as const;

const card = cardState.extend({ operation: z.enum(Object.keys(renderers) as (keyof typeof renderers)[]), changes: z.unknown() });
const reference = /^\[\[config-approval:([\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12})\]\]\s*$/im;
const proposalIdSchema = z.uuid();

export function approvalReference(content: string) {
  return reference.exec(content)?.[1]?.toLowerCase();
}

export function withoutApprovalReference(content: string) {
  return approvalReference(content) ? content.replace(reference, "").trimEnd() : content;
}

function ProfilePreview({ label, value, copy }: { label: string; value: z.infer<typeof profile>; copy: ApprovalCopy }) {
  return (
    <div className="min-w-0 space-y-1 break-words">
      <h4 className="font-medium">{label}</h4>
      <p className="whitespace-pre-wrap">{copy.description}: {value.description || copy.none}</p>
      <p>{copy.starters}</p>
      {!value.conversation_starters.length && <p>{copy.none}</p>}
      {value.conversation_starters.map((starter) => starter.prompt.length > 240 ? (
        <details key={starter.label}>
          <summary className="cursor-pointer">{starter.label}</summary>
          <p className="whitespace-pre-wrap">{starter.prompt}</p>
        </details>
      ) : <p key={starter.label} className="whitespace-pre-wrap"><strong>{starter.label}</strong> {starter.prompt}</p>)}
    </div>
  );
}

export function ConfigApprovalReference({ content }: { content: string }) {
  const id = approvalReference(content);
  return id ? <ConfigApprovalCard proposalId={id} /> : null;
}

export function ConfigApprovalCard({ proposalId }: { proposalId: string }) {
  const wsId = useWorkspaceId();
  const userId = useAuthStore((state) => state.user?.id);
  if (!userId || !proposalIdSchema.safeParse(proposalId).success) return null;
  return <ApprovalCard key={`${wsId}:${userId}:${proposalId}`} wsId={wsId} userId={userId} proposalId={proposalId} />;
}

function ApprovalCard({ wsId, userId, proposalId }: { wsId: string; userId: string; proposalId: string }) {
  const path = `/api/workspaces/${wsId}/confirmations/${proposalId}`;
  const { t } = useT("auth");
  const copy = t(($) => $.config_approval, { returnObjects: true });
  const paths = useWorkspacePaths();
  const queryKey = ["configApproval", wsId, userId, proposalId];
  const client = useQueryClient();
  const loadReceipt = async () => cardState.parse(await getApi().request(path + "/receipt"));
  const query = useQuery({
    queryKey, gcTime: 0, retry: false,
    queryFn: async ({ signal }) => {
      const parsed = card.safeParse(await getApi().request(path, { signal }));
      if (!parsed.success) return null;
      if (parsed.data.status !== "applied") return parsed.data;
      const receipt = await loadReceipt().catch(() => null);
      return { ...parsed.data, applied_at: receipt?.applied_at, continuation: receipt?.continuation };
    },
  });
  const [message, setMessage] = useState("");
  const [missingKey, setMissingKey] = useState(false);
  const deciding = useRef(false);

  const decision = useMutation({
    mutationFn: async (action: "approve" | "decline" | "receipt") => {
      if (action === "receipt") return loadReceipt();
      if (action === "decline") return cardState.parse(await getApi().request(path + "/decline", { method: "POST" }));
      if (!passkeysUsable()) throw new Error(copy.browser);
      const begin = await getApi().request(path + "/passkey-begin", { method: "POST" });
      const { ceremony, options } = PasskeyCeremonySchema.parse(begin);
      const credential = await getPasskey(options).catch(() => { throw new Error(copy.passkey_retry); });
      try {
        return cardState.parse(await getApi().request(path + "/apply", {
          method: "POST", body: JSON.stringify({ ceremony, credential }),
        }));
      } catch {
        return loadReceipt();
      }
    },
    onSuccess: async (result) => {
      await client.cancelQueries({ queryKey });
      client.setQueryData<z.infer<typeof card>>(queryKey, (old) => old && { ...old, ...result, can_decide: false });
    },
    onError: (error, action) => {
      const absent = errorCode(error) === "passkey_not_registered";
      setMissingKey(absent);
      const gone = error instanceof ApiError && (error.status === 404 || error.status === 409);
      setMessage(absent ? copy.passkey_needed : action === "decline" ? copy.decline_failed
        : action === "receipt" ? copy.no_receipt
        : gone ? copy.no_receipt
        : error instanceof ApiError ? copy.verify_failed : error.message);
      if (gone && !absent) void client.invalidateQueries({ queryKey });
    },
    onSettled: () => { deciding.current = false; },
  });

  const data = query.data;
  if (query.isError) return <p className="text-body text-muted-foreground">{copy.unavailable}</p>;
  if (!data) return null;

  const renderer = renderers[data.operation];
  const preview = renderer.render(data.changes, copy);
  const statusText = {
    pending: data.can_decide ? "" : copy.unavailable,
    applied: copy[renderer.applied],
    declined: copy.declined,
    expired: copy.expired,
    stale: copy.stale,
  }[data.status];

  function run(action: "approve" | "decline" | "receipt") {
    if (deciding.current) return;
    deciding.current = true;
    setMessage("");
    setMissingKey(false);
    decision.mutate(action);
  }

  return (
    <section aria-label={copy[renderer.title]} className="my-2 min-w-0 space-y-3 rounded-lg border bg-background p-3 text-body">
      <h3 className="font-semibold">{copy[renderer.title]}{data.target_name && ` · ${data.target_name}`}</h3>
      {preview || <p>{copy.details}</p>}
      {(decision.isPending || statusText) && <p aria-live="polite">{decision.isPending ? copy.checking : statusText}</p>}
      {data.applied_at && <time dateTime={data.applied_at}>{new Date(data.applied_at).toLocaleString()}</time>}
      {data.continuation && <p>{data.continuation.state === "unavailable" ? copy.continuation_unavailable : copy.continuation}</p>}
      {message && <p role="alert">{message}</p>}
      {missingKey && <a className="underline" href={`${paths.settings()}?tab=profile&section=two-step-verification`}>{copy.settings}</a>}
      <div className="flex flex-wrap gap-2">
        {data.status === "pending" && data.can_decide && preview && <>
          <Button type="button" className="min-h-11" disabled={decision.isPending} onClick={() => run("approve")}><KeyRound />{copy.approve}</Button>
          <Button type="button" variant="outline" className="min-h-11" disabled={decision.isPending} onClick={() => run("decline")}>{copy.decline}</Button>
        </>}
        {message && !missingKey && data.status === "pending" && (
          <Button type="button" variant="outline" disabled={decision.isPending} onClick={() => run("receipt")}>{copy.receipt}</Button>
        )}
        {(data.status === "stale" || data.status === "expired") && (
          <Button type="button" variant="outline" onClick={async () => {
            const copied = await copyText(`Please create a fresh approval request for proposal ${proposalId}.`);
            setMessage(copied ? copy.copied : copy.ask_agent);
          }}>{copy.fresh}</Button>
        )}
      </div>
    </section>
  );
}
