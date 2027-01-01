"use client";

import { useId, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { diffArrays, diffWordsWithSpace, type Change } from "diff";
import { api, ApiError, errorCode } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspacePaths } from "@multica/core/paths";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { KeyRound } from "@multica/ui/icons";
import { copyText } from "@multica/ui/lib/clipboard";
import { getPasskey, isPasskeyPromptDismissed, passkeysUsable } from "../auth/passkey";
import { useLocale, useT } from "../i18n";
import { GitHubMark } from "../settings/components/github-mark";

type Props = { workspaceId: string; proposalId: string };
type Preview = Extract<Awaited<ReturnType<typeof api.configApproval>>, { operation: string }>;

function ProfilePreview({ data }: { data: Extract<Preview, { operation: "agent.profile.update.v1" }> }) {
  const { t } = useT("common");
  return <div className="mt-3 grid gap-3 @sm:grid-cols-2">
    {(["before", "after"] as const).map((side) => (
      <section key={side} className="min-w-0 rounded-md border p-3">
        <h4 className="mb-2 font-semibold">{side === "before" ? t(($) => $.config_approval.before) : t(($) => $.config_approval.after)}</h4>
        <div className="text-caption font-medium">{t(($) => $.config_approval.description)}</div>
        <p className="mt-1 break-words whitespace-pre-wrap">{data.changes[side].description || t(($) => $.config_approval.no_description)}</p>
        <div className="mt-3 text-caption font-medium">{t(($) => $.config_approval.conversation_starters)}</div>
        {data.changes[side].conversation_starters.length ? <ol className="mt-1 list-decimal space-y-2 ps-5">
          {data.changes[side].conversation_starters.map(({ label, prompt }, index) => (
            <li key={index} className="break-words">
              <span className="font-medium">{label}</span>
              {prompt.length > 240 ? <details>
                <summary className="cursor-pointer text-muted-foreground">{t(($) => $.config_approval.show_prompt)}</summary>
                <p className="whitespace-pre-wrap">{prompt}</p>
              </details> : <p className="whitespace-pre-wrap">{prompt}</p>}
            </li>
          ))}
        </ol> : <p>{t(($) => $.config_approval.no_starters)}</p>}
      </section>
    ))}
  </div>;
}

function RepositoryPreview({ data }: { data: Extract<Preview, { operation: "workspace.repo.add.v1" }> }) {
  const { t } = useT("common");
  const [repo] = data.changes;
  const match = repo.url.match(/^(?:https?:\/\/(?:www\.)?github\.com\/|ssh:\/\/git@github\.com(?::22)?\/|git@github\.com:)([a-z0-9-]+\/[\w.-]+?)\/?$/i);
  const path = match?.[1]?.replace(/\.git$/i, "");
  const github = path && !/\/(?:\.{0,2})$/.test(path) ? `https://github.com/${path}` : null;
  return <div className="mt-3 space-y-2">
    {github ? <a href={github} target="_blank" rel="noopener noreferrer" className="inline-flex max-w-full items-center gap-2 underline">
      <GitHubMark className="size-4 shrink-0" /> <span className="min-w-0 break-all">{repo.url}</span>
    </a> : <p className="break-all">{repo.url}</p>}
    {repo.description && <p className="break-words whitespace-pre-wrap">{repo.description}</p>}
    {!!repo.sparse_paths?.length && <ul className="list-disc break-all ps-5" aria-label={t(($) => $.config_approval.sparse_paths)}>
      {repo.sparse_paths.map((path) => <li key={path}>{path}</li>)}
    </ul>}
  </div>;
}

const MAX_CONTEXT_DIFF_LENGTH = 24_000;
const MAX_CONTEXT_DIFF_EDITS = 256;

const contextSentences = new Intl.Segmenter(undefined, { granularity: "sentence" });

function contextUnits(context: string) {
  return context.split(/\r?\n/).flatMap((line) => {
    if (line.length > MAX_CONTEXT_DIFF_LENGTH || /^\s*(?:[-+*•]|\d+[.)])\s/.test(line)) return [line.trimEnd()];
    return Array.from(contextSentences.segment(line), ({ segment }) => segment.trim()).filter(Boolean);
  });
}

type ContextPreview = { before: Change[][]; after: Change[][] };

function previewContextChange(before: string, after: string | undefined): ContextPreview {
  const preview: ContextPreview = { before: [], after: [] };
  if (after === undefined || before === after) return preview;

  const oldUnits = contextUnits(before);
  const newUnits = contextUnits(after);
  const units = diffArrays(oldUnits, newUnits, { maxEditLength: MAX_CONTEXT_DIFF_EDITS });
  if (units) {
    let wordBudget = MAX_CONTEXT_DIFF_LENGTH;
    for (const [index, unit] of units.entries()) {
      if (!unit.added && !unit.removed) continue;
      if (unit.added && units[index - 1]?.removed) continue;

      // Pair neighboring removal and insertion runs before comparing their words.
      const following = units[index + 1];
      const removed = unit.removed ? unit.value : [];
      const added = unit.added ? unit.value : following?.added ? following.value : [];
      for (let row = 0; row < Math.max(removed.length, added.length); row++) {
        const previous = removed[row] ?? "";
        const next = added[row] ?? "";
        const length = previous.length + next.length;
        const words = length <= wordBudget
          ? diffWordsWithSpace(previous, next, { maxEditLength: MAX_CONTEXT_DIFF_EDITS })
          : undefined;
        if (length <= wordBudget) wordBudget -= length;
        if (previous) preview.before.push(words?.filter((word) => !word.added) ?? [
          { removed: true, added: false, count: 0, value: previous },
        ]);
        if (next) preview.after.push(words?.filter((word) => !word.removed) ?? [
          { removed: false, added: true, count: 0, value: next },
        ]);
      }
    }
    return preview;
  }

  // Keep the remaining change together when the sentence diff exceeds its edit budget.
  const sharedLength = Math.min(oldUnits.length, newUnits.length);
  let start = 0;
  while (start < sharedLength && oldUnits[start] === newUnits[start]) start++;
  let suffix = 0;
  while (suffix < sharedLength - start && oldUnits.at(-1 - suffix) === newUnits.at(-1 - suffix)) suffix++;
  const previous = oldUnits.slice(start, oldUnits.length - suffix).join("\n");
  const next = newUnits.slice(start, newUnits.length - suffix).join("\n");
  if (previous) preview.before.push([{ removed: true, added: false, count: 0, value: previous }]);
  if (next) preview.after.push([{ removed: false, added: true, count: 0, value: next }]);
  return preview;
}

function WorkspaceSettingsPreview({ data }: { data: Extract<Preview, { operation: "workspace.settings.patch.v1" }> }) {
  const { t } = useT("common");
  const { before, after, filing } = data.changes;
  const oldContext = before.context ?? "";
  const newContext = after.context;
  const contextPreview = useMemo(() => previewContextChange(oldContext, newContext), [oldContext, newContext]);
  return <div className="mt-3">
    {filing && <p>{t(($) => $.config_approval.filed_via, { channel: filing.channel, name: filing.name })}</p>}
    <div className="mt-2 grid gap-3 @sm:grid-cols-2">
      {(["before", "after"] as const).map((side) => {
        const heading = side === "before" ? t(($) => $.config_approval.before) : t(($) => $.config_approval.after);
        return <section key={side} className="min-w-0 rounded-md border p-3">
          <h4 className="mb-2 font-semibold">{heading}</h4>
          {Object.keys(after).map((field) => {
            const value = (side === "before" ? before : after)[field as keyof typeof after];
            return <div key={field} className="mb-2">
              <div className="text-caption font-medium">{field === "context" ? t(($) => $.config_approval.agent_context) : field}</div>
              {field === "context" ? (
                <div role="region" aria-label={heading} tabIndex={0} className="max-h-48 space-y-1 overflow-auto">
                  {contextPreview[side].length ? contextPreview[side].map((sentence, index) => (
                    <p key={index} className="break-words whitespace-pre-wrap">
                      {sentence.map(({ value, removed, added }, part) => removed
                        ? <del key={part} className="rounded-sm bg-destructive/10 text-destructive">{value}</del>
                        : added
                          ? <ins key={part} className="rounded-sm bg-success/12 text-success">{value}</ins>
                          : <span key={part}>{value}</span>)}
                    </p>
                  )) : <p>—</p>}
                </div>
              ) : <p className="break-words whitespace-pre-wrap">{typeof value === "string" ? value || "—" : JSON.stringify(value) ?? "—"}</p>}
            </div>;
          })}
        </section>;
      })}
    </div>
  </div>;
}

type BrakePreview = Extract<Preview, { operation: "workspace.settings.patch.v1" }>;
function isProviderBrake(data: BrakePreview) {
  const after = data.changes.after;
  return after.provider_limits !== undefined && Object.keys(after).length === 1;
}

const brakeProviders = { claude: "Anthropic", codex: "OpenAI" } as const;
const brakeImpactKey = (impact: NonNullable<BrakePreview["provider_brake_impacts"]>[number]) =>
  `${impact.provider}/${impact.agent_id}`;

function ProviderBrakePreview({ data }: { data: BrakePreview }) {
  const locale = useLocale();
  const { t } = useT("common");
  const limits = data.changes.after.provider_limits;
  if (!limits) return null;
  if (!limits.enabled) return <p className="mt-3">{t(($) => $.config_approval.clear_provider_limits)}</p>;
  return <ul className="mt-3 space-y-2">
    {(["claude", "codex"] as const).map((provider) => {
      const limit = limits[provider];
      const destination = provider === "claude" ? "codex" : "claude";
      return limit && <li key={provider} className="break-words">
        <strong>{brakeProviders[provider]}</strong>{": "}{limit.mode === "stop" ? t(($) => $.config_approval.provider_stop_new_runs) : limit.mode} · <time dateTime={limit.until}>{new Date(limit.until).toLocaleString(locale)}</time>
        <p>{limit.reason}</p>
        {limit.mode !== "normal" && <p>{t(($) => $.config_approval.provider_route_destination, { provider: brakeProviders[destination] })}</p>}
      </li>;
    })}
  </ul>;
}

const renderers = {
  "workspace.settings.patch.v1": (data) => data.operation === "workspace.settings.patch.v1" &&
    (isProviderBrake(data) ? <ProviderBrakePreview data={data} /> : <WorkspaceSettingsPreview data={data} />),
  "agent.profile.update.v1": (data) => data.operation === "agent.profile.update.v1" && <ProfilePreview data={data} />,
  "workspace.repo.add.v1": (data) => data.operation === "workspace.repo.add.v1" && <RepositoryPreview data={data} />,
} satisfies Record<Preview["operation"], (data: Preview) => React.ReactNode>;

export function ConfigApprovalCard(props: Props) {
  const userId = useAuthStore((state) => state.user?.id);
  if (!userId) return null;
  return <Approval key={`${userId}:${props.workspaceId}:${props.proposalId}`} {...props} userId={userId} />;
}

function Approval({ workspaceId, proposalId, userId }: Props & { userId: string }) {
  const locale = useLocale();
  const { t } = useT("common");
  const settingsPath = useWorkspacePaths().settings();
  const args = [workspaceId, proposalId] as const;
  const query = useQuery({ queryKey: ["configApproval", ...args, userId], queryFn: () => api.configApproval(...args), gcTime: 0, retry: false });
  const busy = useRef(false);
  const confirmationId = useId();
  const [step, setStep] = useState<"passkey" | "saving">();
  const [failure, setFailure] = useState<"stale" | "failed" | "setup">();
  const [result, setResult] = useState<Awaited<ReturnType<typeof api.configApprovalReceipt>>>();
  const [copied, setCopied] = useState<boolean>();
  const data = query.data;
  const workspaceSettings = data?.operation === "workspace.settings.patch.v1" ? data : undefined;
  const canDecline = workspaceSettings?.can_decline ?? (data?.operation ? data.can_decide : false);
  const [routesNeedCheck, setRoutesNeedCheck] = useState(false);
  const isBrake = workspaceSettings !== undefined && isProviderBrake(workspaceSettings);
  const canApprove = !!data?.operation && data.can_decide && (!workspaceSettings || isBrake);
  const impacts = isBrake ? workspaceSettings.provider_brake_impacts ?? [] : [];
  const impactSnapshot = JSON.stringify(impacts);
  const [confirmation, setConfirmation] = useState({ snapshot: impactSnapshot, keys: [] as string[] });
  const confirmed = confirmation.snapshot === impactSnapshot ? confirmation.keys : [];
  if (confirmation.snapshot !== impactSnapshot) {
    setConfirmation({ snapshot: impactSnapshot, keys: [] });
  }
  const checkingRoutes = isBrake && query.isFetching;
  const routeCheckFailed = isBrake && query.isRefetchError;
  const routesLocked = routesNeedCheck || routeCheckFailed;
  const missingConfirmation = impacts.some((impact) => !confirmed.includes(brakeImpactKey(impact)));
  const approvalLocked = checkingRoutes || routesLocked || missingConfirmation;

  async function recheckRoutes() {
    if (busy.current || checkingRoutes) return;
    // Only an explicit successful check can unlock a stale approval.
    setRoutesNeedCheck(true);
    const refreshed = await query.refetch();
    if (refreshed.isSuccess) setRoutesNeedCheck(false);
  }

  async function decide(action: "apply" | "decline") {
    if (busy.current || checkingRoutes || !data?.operation || !(action === "apply" ? canApprove && !approvalLocked : canDecline)) return;
    busy.current = true;
    setFailure(undefined);
    setStep(action === "apply" ? "passkey" : "saving");
    let sentApply = false;
    let routeRefused = false;
    try {
      if (action === "decline") {
        setResult(await api.configApprovalDecision(...args, action));
      } else if (!passkeysUsable()) {
        setFailure("setup");
      } else {
        const { ceremony, options } = await api.beginConfigApproval(...args);
        const credential = await getPasskey(options);
        setStep("saving");
        sentApply = true;
        setResult(await api.configApprovalDecision(...args, action, {
          ceremony, credential,
          ...(impacts.length > 0 ? { provider_brake_confirmations: impacts.map(brakeImpactKey) } : {}),
        }));
      }
    } catch (error) {
      if (!sentApply && action === "apply" && isPasskeyPromptDismissed(error)) return;
      const recovered = sentApply ? await api.configApprovalReceipt(...args).catch(() => undefined) : undefined;
      if (recovered) setResult(recovered);
      else if (errorCode(error) === "provider_brake_confirmation_required") {
        routeRefused = true;
        setConfirmation({ snapshot: impactSnapshot, keys: [] });
        setRoutesNeedCheck(true);
      } else if (["passkey_not_registered", "passkeys_not_available"].includes(errorCode(error) ?? "")) setFailure("setup");
      else setFailure(error instanceof ApiError && error.status === 409 ? "stale" : "failed");
    } finally {
      busy.current = false;
      setStep(undefined);
      if (!routeRefused) void query.refetch();
    }
  }

  if (query.isError && !isBrake) return <p role="status">{t(($) => $.config_approval.unavailable)}</p>;
  if (!data?.operation) return null;
  const status = result?.status ?? data.status;
  const stale = status === "expired" || status === "stale" || failure === "stale" || (status === "pending" && !canDecline);
  const pending = status === "pending" && !stale;
  const time = result?.applied_at ?? data.applied_at;
  return <section className="mt-3 @container rounded-lg border bg-card p-4 text-body">
    <h3 className="font-semibold">{data.operation === "workspace.repo.add.v1"
      ? t(($) => $.config_approval.add_repo)
      : isBrake ? t(($) => $.config_approval.provider_limits)
      : workspaceSettings ? t(($) => $.config_approval.workspace_settings)
      : t(($) => $.config_approval.update_profile, { agent: data.target_name || t(($) => $.config_approval.agent) })}</h3>
    {pending && renderers[data.operation](data)}
    {pending && impacts.length > 0 && <fieldset className="mt-3 space-y-2" disabled={!!step || checkingRoutes || routesLocked}>
      <legend className="font-semibold">{t(($) => $.config_approval.no_provider_route)}</legend>
      {impacts.map((impact) => {
        const key = brakeImpactKey(impact);
        const id = `${confirmationId}-${key}`;
        return <label key={key} htmlFor={id} className="flex min-h-11 items-start gap-2 break-words">
          <Checkbox id={id} className="mt-1" disabled={!!step || checkingRoutes || routesLocked} checked={confirmed.includes(key)} onCheckedChange={(checked) => {
            setConfirmation({
              snapshot: impactSnapshot,
              keys: checked ? [...confirmed, key] : confirmed.filter((id) => id !== key),
            });
          }} />
          <span>
            {t(($) => $.config_approval.confirm_provider_hold, { agent: impact.name, provider: brakeProviders[impact.provider] })}
            {impact.autopilots.length > 0 && <span className="block text-muted-foreground">{impact.autopilots.join(", ")}</span>}
            {impact.private_autopilots > 0 && <span className="block text-muted-foreground">
              {t(($) => $.config_approval.private_autopilots, { count: impact.private_autopilots })}
            </span>}
          </span>
        </label>;
      })}
    </fieldset>}
    {pending && isBrake && (impacts.length > 0 || routesLocked || checkingRoutes) && (
      <Button type="button" className="mt-3 min-h-11" variant="outline" disabled={!!step || checkingRoutes}
        onClick={() => void recheckRoutes()}>
        {routeCheckFailed ? t(($) => $.config_approval.retry_provider_route_check) : t(($) => $.config_approval.recheck_provider_routes)}
      </Button>
    )}
    <div className="mt-3" aria-live="polite">
      {status === "applied" && <p className="font-medium">{t(($) => $.config_approval.verified)}{time && <> · <time dateTime={time}>{new Date(time).toLocaleString(locale)}</time></>}</p>}
      {status === "declined" && <p>{t(($) => $.config_approval.declined)}</p>}
      {step === "passkey" && <p>{t(($) => $.config_approval.prompt)}</p>}
      {step === "saving" && <p>{t(($) => $.config_approval.applying)}</p>}
      {stale && <p>{t(($) => $.config_approval.stale)}</p>}
      {failure === "failed" && <p>{t(($) => $.config_approval.failed)}</p>}
      {pending && checkingRoutes && <p>{t(($) => $.config_approval.checking_provider_routes)}</p>}
      {pending && !checkingRoutes && routeCheckFailed && <p>{t(($) => $.config_approval.provider_route_check_failed)}</p>}
      {pending && !checkingRoutes && !routeCheckFailed && routesNeedCheck && <p>{t(($) => $.config_approval.provider_routes_changed)}</p>}
      {failure === "setup" && <p>{t(($) => $.config_approval.setup)}{" "}
        <a className="underline" href={`${settingsPath}?tab=profile&section=two-step-verification`}>{t(($) => $.config_approval.settings)}</a>.</p>}
      {pending && workspaceSettings?.waiting_for_review && <p>{t(($) => $.config_approval.waiting_for_review)}</p>}
      {pending && data.expires_at && <p>{t(($) => $.config_approval.expires, { time: new Date(data.expires_at).toLocaleString(locale) })}</p>}
    </div>
    {(stale || failure === "failed") && <Button type="button" className="mt-3 min-h-11" variant="outline" onClick={async () => {
      setCopied(await copyText(`Please file a fresh configuration approval for proposal ${proposalId}. Keep the proposed values inside the approval card.`));
    }}>{t(($) => $.config_approval.request_again)}</Button>}
    {copied !== undefined && <p role="status">{copied ? t(($) => $.config_approval.request_copied) : t(($) => $.config_approval.request_copy_failed)}</p>}
    {pending && canDecline && <div className="mt-3 flex flex-wrap gap-2">
      {canApprove && <Button type="button" className="min-h-11" disabled={!!step || approvalLocked} onClick={() => void decide("apply")}><KeyRound /> {t(($) => $.config_approval.approve)}</Button>}
      <Button type="button" className="min-h-11" variant="outline" disabled={!!step || checkingRoutes} onClick={() => void decide("decline")}>{t(($) => $.config_approval.decline)}</Button>
    </div>}
  </section>;
}
