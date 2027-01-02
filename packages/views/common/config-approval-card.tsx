"use client";

import { useEffect, useId, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { diffArrays, diffWords, diffWordsWithSpace, type Change } from "diff";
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
import { formatExactTime, formattableTimeZone } from "./relative-time";
import { useViewingTimezone } from "./use-viewing-timezone";

type Props = { workspaceId: string; proposalId: string };
type ApprovalData = Awaited<ReturnType<typeof api.configApproval>>;
type Preview = Extract<Awaited<ReturnType<typeof api.configApproval>>, { operation: string }>;

function visibleApprovalText(value: string) {
  return value.replace(/[\p{Cc}\p{Cf}\p{Default_Ignorable_Code_Point}\p{Zl}\p{Zp}]/gu, (character) =>
    character === "\n" ? character : `⟦U+${character.codePointAt(0)!.toString(16).toUpperCase().padStart(4, "0")}⟧`,
  );
}

function ProfilePreview({ data }: { data: Extract<Preview, { operation: "agent.profile.update.v1" }> }) {
  const { t } = useT("common");
  return <div className="mt-3 grid gap-3 @sm:grid-cols-2">
    {(["before", "after"] as const).map((side) => (
      <section key={side} className="min-w-0 rounded-md border p-3">
        <h4 className="mb-2 font-semibold">{side === "before" ? t(($) => $.config_approval.before) : t(($) => $.config_approval.after)}</h4>
        <div className="text-caption font-medium">{t(($) => $.config_approval.description)}</div>
        <p className="mt-1 break-words whitespace-pre-wrap">{visibleApprovalText(data.changes[side].description) || t(($) => $.config_approval.no_description)}</p>
        <div className="mt-3 text-caption font-medium">{t(($) => $.config_approval.conversation_starters)}</div>
        {data.changes[side].conversation_starters.length ? <ol className="mt-1 list-decimal space-y-2 ps-5">
          {data.changes[side].conversation_starters.map(({ label, prompt }, index) => (
            <li key={index} className="break-words">
              <span className="font-medium">{visibleApprovalText(label)}</span>
              {prompt.length > 240 ? <details>
                <summary className="cursor-pointer text-muted-foreground">{t(($) => $.config_approval.show_prompt)}</summary>
                <p className="whitespace-pre-wrap">{visibleApprovalText(prompt)}</p>
              </details> : <p className="whitespace-pre-wrap">{visibleApprovalText(prompt)}</p>}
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
      <GitHubMark className="size-4 shrink-0" /> <span className="min-w-0 break-all">{visibleApprovalText(repo.url)}</span>
    </a> : <p className="break-all">{visibleApprovalText(repo.url)}</p>}
    {repo.description && <p className="break-words whitespace-pre-wrap">{visibleApprovalText(repo.description)}</p>}
    {!!repo.sparse_paths?.length && <ul className="list-disc break-all ps-5" aria-label={t(($) => $.config_approval.sparse_paths)}>
      {repo.sparse_paths.map((path) => <li key={path}>{visibleApprovalText(path)}</li>)}
    </ul>}
  </div>;
}

const MAX_CONTEXT_DIFF_LENGTH = 24_000;
const MAX_CONTEXT_DIFF_EDITS = 256;

const contextSentences = new Intl.Segmenter(undefined, { granularity: "sentence" });
const contextHeading = /^ {0,3}#{1,6}[ \t]+\S/;

function contextUnits(context: string) {
  return context.split(/(\r\n|\r|\n)/).flatMap((line) => {
    if (line.length > MAX_CONTEXT_DIFF_LENGTH || contextHeading.test(line) || /^\s*(?:[-+*•]|\d+[.)])\s/.test(line)) return [line];
    return Array.from(contextSentences.segment(line), ({ segment }) => segment);
  });
}

function contextHeadings(units: string[]) {
  let heading: string | undefined;
  return units.map((unit) => {
    if (contextHeading.test(unit)) heading = unit;
    return heading;
  });
}

type ContextRow = { heading?: string; parts: Change[] };
type ContextPreview = { before: ContextRow[]; after: ContextRow[]; count: number; whitespaceOnly?: boolean; spacingAlsoChanged?: boolean };

const withoutWhitespace = (text: string) => text.replace(/\s+/gu, "");

function whitespaceByTextOffset(text: string) {
  const gaps = new Map<number, string>();
  let whitespaceLength = 0;
  for (const match of text.matchAll(/\s+/gu)) {
    gaps.set(match.index - whitespaceLength, match[0]);
    whitespaceLength += match[0].length;
  }
  return gaps;
}

function countWhitespaceChanges(before: string, after: string) {
  const oldGaps = whitespaceByTextOffset(before);
  const newGaps = whitespaceByTextOffset(after);
  const offsets = new Set([...oldGaps.keys(), ...newGaps.keys()]);
  return Array.from(offsets).filter((offset) => oldGaps.get(offset) !== newGaps.get(offset)).length;
}

function countContextChanges(before: string, after: string): number | undefined {
  const words = diffWords(before, after, { maxEditLength: MAX_CONTEXT_DIFF_EDITS });
  if (!words) return undefined;
  let count = 0;
  for (let index = 0; index < words.length; index++) {
    const word = words[index]!;
    if (word.removed && words[index + 1]?.added) {
      const replacement = words[++index]!;
      if (withoutWhitespace(word.value) !== withoutWhitespace(replacement.value)) count++;
    } else if ((word.added || word.removed) && withoutWhitespace(word.value)) {
      count++;
    }
  }
  return count;
}

function hasExtraSpacingChange(before: string, after: string) {
  const words = diffWordsWithSpace(before, after, { maxEditLength: MAX_CONTEXT_DIFF_EDITS });
  if (!words) return false;
  for (let index = 0; index < words.length; index++) {
    const word = words[index]!;
    if (!word.added && !word.removed) continue;
    const paired = word.removed && words[index + 1]?.added;
    const replacement = paired ? words[++index]!.value : "";
    if (!word.value.trim() || (paired && !replacement.trim())) return true;
    if (paired && (word.value.match(/^\s*/u)?.[0] !== replacement.match(/^\s*/u)?.[0]
      || word.value.match(/\s*$/u)?.[0] !== replacement.match(/\s*$/u)?.[0])) return true;

    // Ordinary spaces can be part of inserting or replacing a phrase.
    const oldGaps = word.value.match(/\s+/gu) ?? [];
    const newGaps = replacement.match(/\s+/gu) ?? [];
    if (oldGaps.length === newGaps.length) {
      if (oldGaps.some((gap, offset) => gap !== newGaps[offset])) return true;
    } else if (oldGaps.filter((gap) => gap !== " ").join("|") !== newGaps.filter((gap) => gap !== " ").join("|")) {
      return true;
    }
  }
  return false;
}

function previewContextChange(before: string, after: string | undefined): ContextPreview {
  const preview: ContextPreview = { before: [], after: [], count: 0 };
  if (after === undefined || before === after) return preview;

  preview.whitespaceOnly = withoutWhitespace(before) === withoutWhitespace(after);
  const wordChangeCount = preview.whitespaceOnly
    ? countWhitespaceChanges(before, after)
    : countContextChanges(before, after);
  const oldUnits = contextUnits(before);
  const newUnits = contextUnits(after);
  const oldHeadings = contextHeadings(oldUnits);
  const newHeadings = contextHeadings(newUnits);
  const units = diffArrays(oldUnits, newUnits, { maxEditLength: MAX_CONTEXT_DIFF_EDITS });
  let oldOffset = 0;
  let newOffset = 0;
  let wordBudget = MAX_CONTEXT_DIFF_LENGTH;

  function addChanges(removed: string[], added: string[]) {
    if (wordChangeCount === undefined && withoutWhitespace(removed.join("")) !== withoutWhitespace(added.join(""))) {
      preview.count++;
    }
    for (let index = 0; index < Math.max(removed.length, added.length); index++) {
      const previous = removed[index] ?? "";
      const next = added[index] ?? "";
      const length = previous.length + next.length;
      const words = length <= wordBudget
        ? diffWordsWithSpace(previous, next, { maxEditLength: MAX_CONTEXT_DIFF_EDITS })
        : undefined;
      if (length <= wordBudget) wordBudget -= length;
      if (previous) preview.before.push({
        heading: oldHeadings[oldOffset + index],
        parts: words?.filter((word) => !word.added) ?? [{ removed: true, added: false, count: 0, value: previous }],
      });
      if (next) preview.after.push({
        heading: newHeadings[newOffset + index],
        parts: words?.filter((word) => !word.removed) ?? [{ removed: false, added: true, count: 0, value: next }],
      });
    }
    oldOffset += removed.length;
    newOffset += added.length;
  }

  if (units) {
    for (let index = 0; index < units.length; index++) {
      const unit = units[index]!;
      if (unit.removed) {
        const following = units[index + 1];
        addChanges(unit.value, following?.added ? following.value : []);
        if (following?.added) index++;
      } else if (unit.added) {
        addChanges([], unit.value);
      } else {
        oldOffset += unit.value.length;
        newOffset += unit.value.length;
      }
    }
  } else {
    // Keep all text in the changed block when the diff exceeds its edit budget.
    const sharedLength = Math.min(oldUnits.length, newUnits.length);
    while (oldOffset < sharedLength && oldUnits[oldOffset] === newUnits[oldOffset]) oldOffset++;
    newOffset = oldOffset;
    let suffix = 0;
    while (suffix < sharedLength - oldOffset && oldUnits.at(-1 - suffix) === newUnits.at(-1 - suffix)) suffix++;
    addChanges(oldUnits.slice(oldOffset, oldUnits.length - suffix), newUnits.slice(newOffset, newUnits.length - suffix));
  }
  preview.count = wordChangeCount ?? preview.count;
  preview.spacingAlsoChanged = !preview.whitespaceOnly && preview.count > 0 && hasExtraSpacingChange(before, after);
  return preview;
}

function visibleContextText(value: string, changed: boolean) {
  const text = visibleApprovalText(value);
  if (!changed) return text;
  return text.replaceAll("\n", "↵\n").replace(/^ +$|^ +(?=\S)/g, (spaces) => "·".repeat(spaces.length));
}

function WorkspaceSettingsPreview({ data }: { data: Extract<Preview, { operation: "workspace.settings.patch.v1" }> }) {
  const { t } = useT("common");
  const { before, after, filing } = data.changes;
  const oldContext = before.context ?? "";
  const newContext = after.context;
  const contextPreview = useMemo(() => previewContextChange(oldContext, newContext), [oldContext, newContext]);
  return <div className="mt-3">
    {filing && <p>{t(($) => $.config_approval.filed_via, { channel: visibleApprovalText(filing.channel), name: visibleApprovalText(filing.name) })}</p>}
    {data.reason && <div className="mt-2">
      <div className="text-caption font-medium">{t(($) => $.config_approval.request_reason)}</div>
      <p className="break-words whitespace-pre-wrap">{visibleApprovalText(data.reason)}</p>
    </div>}
    {newContext !== undefined && <p className="mt-2 font-medium">{contextPreview.whitespaceOnly
      ? t(($) => $.config_approval.context_whitespace_count, { count: contextPreview.count })
      : t(($) => $.config_approval.context_change_count, { count: contextPreview.count })}</p>}
    {contextPreview.spacingAlsoChanged && <p>{t(($) => $.config_approval.context_spacing_also_changed)}</p>}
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
                  {contextPreview[side].length ? contextPreview[side].map(({ heading: sectionHeading, parts }, index, rows) => (
                    <div key={index}>
                      {sectionHeading && sectionHeading !== rows[index - 1]?.heading && <div className="break-words font-medium">{visibleApprovalText(sectionHeading)}</div>}
                    <p className="break-words whitespace-pre-wrap">
                      {parts.map(({ value, removed, added }, part) => removed
                        ? <del key={part} className="rounded-sm bg-destructive/10 text-destructive">{visibleContextText(value, true)}</del>
                        : added
                          ? <ins key={part} className="rounded-sm bg-success/12 text-success">{visibleContextText(value, true)}</ins>
                          : <span key={part}>{visibleContextText(value, false)}</span>)}
                    </p>
                    </div>
                  )) : <p>—</p>}
                </div>
              ) : <p className="break-words whitespace-pre-wrap">{visibleApprovalText(typeof value === "string" ? value || "—" : JSON.stringify(value) ?? "—")}</p>}
            </div>;
          })}
        </section>;
      })}
    </div>
  </div>;
}

function MachinePausePreview({ data }: { data: Extract<Preview, { operation: "machine.pause.update.v1" }> }) {
  const { t } = useT("common");
  const { changes, reason } = data;
  return <dl className="mt-3 space-y-2 break-words">
    <div>{changes.paused ? t(($) => $.config_approval.pause_effect) : t(($) => $.config_approval.resume_effect)}</div>
    {changes.paused && <div>
      <dt className="text-caption font-medium">{t(($) => $.config_approval.pause_reason)}</dt>
      <dd className="whitespace-pre-wrap">{visibleApprovalText(changes.pause_reason)}</dd>
    </div>}
    <div>
      <dt className="text-caption font-medium">{t(($) => $.config_approval.request_reason)}</dt>
      <dd className="whitespace-pre-wrap">{visibleApprovalText(reason)}</dd>
    </div>
    <div>
      <dt className="text-caption font-medium">{t(($) => $.config_approval.active_runs)}</dt>
      <dd>{changes.active_runs}</dd>
    </div>
  </dl>;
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
        <p>{visibleApprovalText(limit.reason)}</p>
        {limit.mode !== "normal" && <p>{t(($) => $.config_approval.provider_route_destination, { provider: brakeProviders[destination] })}</p>}
      </li>;
    })}
  </ul>;
}

const renderers = {
  "workspace.settings.patch.v1": (data) => data.operation === "workspace.settings.patch.v1" &&
    (isProviderBrake(data) ? <ProviderBrakePreview data={data} /> : <WorkspaceSettingsPreview data={data} />),
  "machine.pause.update.v1": (data) => data.operation === "machine.pause.update.v1" && <MachinePausePreview data={data} />,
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
  const timeZone = formattableTimeZone(useViewingTimezone());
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
  if (!data) return null;
  if (!data.operation) return <WaitingApproval data={data} workspaceId={workspaceId} proposalId={proposalId}
    onConflict={() => void query.refetch()} />;
  const status = result?.status ?? data.status;
  const stale = status === "expired" || status === "stale" || failure === "stale" || (status === "pending" && !canDecline);
  const pending = status === "pending" && !stale;
  const time = result?.applied_at ?? data.applied_at;
  let title;
  switch (data.operation) {
    case "workspace.settings.patch.v1":
      title = t(($) => $.config_approval.workspace_settings);
      if (isBrake) title = t(($) => $.config_approval.provider_limits);
      else if (data.changes.after.context !== undefined && Object.keys(data.changes.after).length === 1) title = t(($) => $.config_approval.update_agent_context);
      break;
    case "machine.pause.update.v1": {
      const values = { machine: visibleApprovalText(data.changes.machine_name) };
      title = data.changes.paused ? t(($) => $.config_approval.pause_machine, values) : t(($) => $.config_approval.resume_machine, values);
      break;
    }
    case "workspace.repo.add.v1":
      title = t(($) => $.config_approval.add_repo);
      break;
    case "agent.profile.update.v1":
      title = t(($) => $.config_approval.update_profile, { agent: visibleApprovalText(data.target_name ?? "") || t(($) => $.config_approval.agent) });
      break;
  }
  return <section className="mt-3 @container rounded-lg border bg-card p-4 text-body">
    <h3 className="break-words font-semibold">{title}</h3>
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
      {workspaceSettings?.another_pending && <p>{t(($) => $.config_approval.another_context_pending)}</p>}
      {pending && workspaceSettings?.waiting_for_review && <p>{t(($) => $.config_approval.waiting_for_review)}</p>}
      {pending && !workspaceSettings?.waiting_for_review && data.expires_at && <p>{t(($) => $.config_approval.answer_by, { time: formatExactTime(data.expires_at, locale, timeZone) })}</p>}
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

function WaitingApproval({ data, workspaceId, proposalId, onConflict }: Props & { data: ApprovalData; onConflict: () => void }) {
  const { t } = useT("common");
  const locale = useLocale();
  const [sending, setSending] = useState(false);
  const [failed, setFailed] = useState(false);
  const [result, setResult] = useState<Awaited<ReturnType<typeof api.remindConfigApproval>>>();
  const busy = useRef(false);
  const confirmation = useRef<HTMLParagraphElement>(null);
  useEffect(() => {
    if (result) confirmation.current?.focus();
  }, [result]);
  if (data.status === "applied" || data.status === "declined" || data.status === "stale") return (
    <p className="mt-3 rounded-lg border bg-card p-4" role="status">
      {data.status === "stale" ? t(($) => $.config_approval.stale)
        : data.status === "applied" ? t(($) => $.config_approval.verified) : t(($) => $.config_approval.declined)}
    </p>
  );
  const waiting = data.waiting;
  if (data.status !== "pending" || !waiting) return null;
  const next = result?.next_at ?? waiting.next_at;
  const cooldown = next && Date.parse(next) > Date.now() ? next : undefined;
  async function remind() {
    if (busy.current || cooldown) return;
    busy.current = true;
    setSending(true);
    setFailed(false);
    try {
      setResult(await api.remindConfigApproval(workspaceId, proposalId));
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) onConflict();
      setFailed(true);
    } finally {
      busy.current = false;
      setSending(false);
    }
  }
  return <section className="mt-3 space-y-2 rounded-lg border bg-card p-4 text-body">
    <h3 className="font-semibold">{waiting.ask_in_issue
      ? t(($) => $.config_approval.ask_shared_issue) : t(($) => $.config_approval.waiting_title)}</h3>
    <p className="break-words">{t(($) => $.config_approval.waiting_owner, { name: waiting.owner_name })}</p>
    {waiting.ask_in_issue && <p>{t(($) => $.config_approval.ask_shared_issue_hint)}</p>}
    {waiting.can_remind && !cooldown && <Button type="button" className="min-h-11" variant="outline"
      aria-disabled={sending} onClick={() => void remind()}>
      {sending ? t(($) => $.config_approval.remind_sending) : failed ? t(($) => $.config_approval.remind_retry) : t(($) => $.config_approval.remind)}
    </Button>}
    <div aria-live="polite">
      {failed && <p>{t(($) => $.config_approval.remind_failed)}</p>}
      {cooldown && <p ref={confirmation} tabIndex={-1}>
        {result?.sent ? t(($) => $.config_approval.remind_sent) : t(($) => $.config_approval.remind_already)}{" "}
        {t(($) => $.config_approval.remind_next, { time: new Date(cooldown).toLocaleString(locale) })}
      </p>}
    </div>
  </section>;
}
