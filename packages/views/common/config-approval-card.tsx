"use client";

import { useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, ApiError, errorCode } from "@multica/core/api";
import { Button } from "@multica/ui/components/ui/button";
import { KeyRound } from "@multica/ui/icons";
import { getPasskey, isPasskeyPromptDismissed, passkeysUsable } from "../auth/passkey";
import { useT } from "../i18n";
import { GitHubMark } from "../settings/components/github-mark";

type Props = {
  workspaceId: string;
  proposalId: string;
  passkeySettingsHref?: string;
  onRequestAgain?: () => Promise<unknown>;
};

type Preview = Extract<Awaited<ReturnType<typeof api.configApproval>>, { operation: string }>;

function renderApprovalPreview(data: Preview, t: ReturnType<typeof useT<"common">>["t"]): React.JSX.Element {
  switch (data.operation) {
    case "agent.profile.update.v1":
      return (
        <div className="mt-3 grid gap-3 @sm:grid-cols-2">
          {(["before", "after"] as const).map((side) => (
            <section key={side} aria-label={side === "before" ? t(($) => $.config_approval.before) : t(($) => $.config_approval.after)} className="min-w-0 rounded-md border p-3">
              <h4 className="mb-2 font-semibold">{side === "before" ? t(($) => $.config_approval.before) : t(($) => $.config_approval.after)}</h4>
              <ProfileValues value={data.changes[side]} />
            </section>
          ))}
        </div>
      );
    case "workspace.repo.add.v1":
      return <RepositoryValues repo={data.changes[0]} />;
  }
}

type Decision = { status: "applied" | "declined"; applied_at?: string };
type Step = "passkey" | "apply" | "decline" | "request";
type Failure = "stale" | "failed" | "setup" | "request";

function ProfileValues({ value }: { value: {
  description: string;
  conversation_starters: { label: string; prompt: string }[];
} }) {
  const { t } = useT("common");
  return (
    <>
      <div className="text-caption font-medium">{t(($) => $.config_approval.description)}</div>
      <p className="mt-1 break-words whitespace-pre-wrap">{value.description || t(($) => $.config_approval.no_description)}</p>
      <div className="mt-3 text-caption font-medium">{t(($) => $.config_approval.conversation_starters)}</div>
      {value.conversation_starters.length === 0 ? <p>{t(($) => $.config_approval.no_starters)}</p> : (
        <ol className="mt-1 list-decimal space-y-2 ps-5">
          {value.conversation_starters.map(({ label, prompt }, index) => (
            <li key={index} className="break-words">
              <span className="font-medium">{label}</span>
              {prompt.length > 240 ? (
                <details>
                  <summary className="cursor-pointer text-muted-foreground">{t(($) => $.config_approval.show_prompt)}</summary>
                  <p className="whitespace-pre-wrap">{prompt}</p>
                </details>
              ) : <p className="whitespace-pre-wrap">{prompt}</p>}
            </li>
          ))}
        </ol>
      )}
    </>
  );
}

function RepositoryValues({ repo }: { repo: { url: string; description?: string; sparse_paths?: string[] } }) {
  const { t } = useT("common");
  const github = /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/?$/i.test(repo.url);
  return (
    <div className="mt-2 space-y-2 break-all">
      {github ? (
        <a href={repo.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-2 underline">
          <GitHubMark className="size-4 shrink-0" /> {repo.url}
        </a>
      ) : <p>{repo.url}</p>}
      {repo.description && <p className="whitespace-pre-wrap">{repo.description}</p>}
      {!!repo.sparse_paths?.length && (
        <ul className="list-disc ps-5" aria-label={t(($) => $.config_approval.sparse_paths)}>
          {repo.sparse_paths.map((path) => <li key={path}>{path}</li>)}
        </ul>
      )}
    </div>
  );
}

export function ConfigApprovalCard(props: Props) {
  return <Approval key={props.proposalId} {...props} />;
}

function Approval({ workspaceId, proposalId, passkeySettingsHref, onRequestAgain }: Props) {
  const { t } = useT("common");
  const args = [workspaceId, proposalId] as const;
  const query = useQuery({
    queryKey: ["configApproval", ...args],
    queryFn: () => api.configApproval(...args),
    gcTime: 0,
    staleTime: 0,
    retry: false,
  });
  const busy = useRef(false);
  const [step, setStep] = useState<Step>();
  const [failure, setFailure] = useState<Failure>();
  const [decision, setDecision] = useState<Decision>();
  const [requested, setRequested] = useState(false);
  const data = query.data;
  const status = decision?.status ?? data?.status;
  const receipt = useQuery({
    queryKey: ["configApprovalReceipt", ...args],
    queryFn: () => api.configApprovalReceipt(...args),
    enabled: Boolean(data?.operation && status === "applied" && !decision),
    retry: false,
    gcTime: 0,
  });

  async function decide(action: "apply" | "decline") {
    if (busy.current || !data?.operation || !data.can_decide) return;
    busy.current = true;
    setFailure(undefined);
    setStep(action === "apply" ? "passkey" : "decline");
    let sentApply = false;
    try {
      if (action === "decline") {
        setDecision(await api.configApprovalDecision(...args, action));
        return;
      }
      if (!passkeysUsable()) {
        setFailure("setup");
        return;
      }
      const { ceremony, options } = await api.beginConfigApproval(...args);
      const credential = await getPasskey(options);
      setStep("apply");
      sentApply = true;
      setDecision(await api.configApprovalDecision(...args, action, { ceremony, credential }));
      void query.refetch();
    } catch (error) {
      if (isPasskeyPromptDismissed(error) && !sentApply) return;
      if (sentApply) {
        const recovered = await api.configApprovalReceipt(...args).catch(() => undefined);
        if (recovered) {
          setDecision(recovered);
          void query.refetch();
          return;
        }
      }
      if (["passkey_not_registered", "passkeys_not_available"].includes(errorCode(error) ?? "")) setFailure("setup");
      else setFailure(error instanceof ApiError && error.status === 409 ? "stale" : "failed");
    } finally {
      busy.current = false;
      setStep(undefined);
    }
  }

  async function requestAgain() {
    if (busy.current || !onRequestAgain) return;
    busy.current = true;
    setStep("request");
    try {
      await onRequestAgain();
      setRequested(true);
    } catch {
      setFailure("request");
    } finally {
      busy.current = false;
      setStep(undefined);
    }
  }

  if (query.isPending) return null;
  if (query.isError) return <p role="status">{t(($) => $.config_approval.unavailable)}</p>;
  if (!data?.operation) return null;
  const profile = data.operation === "agent.profile.update.v1";
  const stale = status === "expired" || status === "stale" || failure === "stale";
  const pending = status === "pending" && !stale;
  const failed = failure === "failed";
  const time = decision?.applied_at ?? receipt.data?.applied_at;
  return (
    <section aria-label={t(($) => $.config_approval.title)} className="mt-3 @container rounded-lg border bg-card p-4 text-body">
      <h3 className="font-semibold">
        {profile ? t(($) => $.config_approval.update_profile, { agent: data.target_name || t(($) => $.config_approval.agent) })
          : t(($) => $.config_approval.add_repo)}
      </h3>
      {pending && renderApprovalPreview(data, t)}
      <div className="mt-3" aria-live="polite">
        {status === "applied" && <p className="font-medium">{t(($) => $.config_approval.verified)}</p>}
        {status === "applied" && time && <p>
          {data.applied_name && <>{data.applied_name} · </>}
          <time dateTime={time}>{new Date(time).toLocaleString()}</time>
        </p>}
        {status === "declined" && <p>{t(($) => $.config_approval.declined)}</p>}
        {step === "passkey" && <p><KeyRound className="me-1 inline size-4" /> {t(($) => $.config_approval.prompt)}</p>}
        {step === "apply" && <p>{t(($) => $.config_approval.applying)}</p>}
        {stale && <p>{t(($) => $.config_approval.stale)}</p>}
        {failed && <p>{t(($) => $.config_approval.failed)}</p>}
        {failure === "request" && <p>{t(($) => $.config_approval.retry_failed)}</p>}
        {requested && <p>{t(($) => $.config_approval.requested)}</p>}
        {failure === "setup" && (
          <p>{t(($) => $.config_approval.setup)}{" "}
            {passkeySettingsHref ? <a className="underline" href={passkeySettingsHref}>{t(($) => $.config_approval.settings)}</a>
              : t(($) => $.config_approval.settings)}.
          </p>
        )}
        {pending && data.expires_at && (
          <p className="text-muted-foreground">{t(($) => $.config_approval.expires, { time: new Date(data.expires_at).toLocaleString() })}</p>
        )}
        {pending && !data.can_decide && <p>{t(($) => $.config_approval.closed)}</p>}
      </div>
      {pending && data.can_decide && (
        <div className="mt-3 flex flex-wrap gap-2">
          <Button type="button" className="min-h-11" disabled={!!step} onClick={() => void decide("apply")}>
            <KeyRound /> {t(($) => $.config_approval.approve)}
          </Button>
          <Button type="button" className="min-h-11" variant="outline" disabled={!!step} onClick={() => void decide("decline")}>
            {t(($) => $.config_approval.decline)}
          </Button>
        </div>
      )}
      {(stale || failed || failure === "request") && onRequestAgain && !requested && (
        <Button type="button" className="mt-3 min-h-11" variant="outline" disabled={!!step} onClick={() => void requestAgain()}>
          {t(($) => $.config_approval.request_again)}
        </Button>
      )}
    </section>
  );
}
