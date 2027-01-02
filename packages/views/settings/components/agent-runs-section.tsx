"use client";

import { useId, useRef, useState, useSyncExternalStore } from "react";
import { onlineManager, useQuery } from "@tanstack/react-query";
import { api, errorCode } from "@multica/core/api";
import { useDispatchPause, type DispatchPause, type DispatchPauseInput } from "@multica/core/workspace/dispatch-pause";
import type { Workspace } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Collapsible, CollapsibleContent } from "@multica/ui/components/ui/collapsible";
import { getPasskey, isPasskeyPromptDismissed, passkeysUsable } from "../../auth/passkey";
import { useT } from "../../i18n";
import { useDispatchPauseAction, useDispatchPauseDetails } from "../../workspace/dispatch-pause-text";
import { PauseFields } from "./dispatch-pause-fields";
import { SettingsCard, SettingsRow, SettingsSection } from "./settings-layout";

type StopIntent = Parameters<typeof api.beginWorkspaceStop>[1];
type Choice = "pause" | "stop";

const actionClass = "max-sm:min-h-11 any-pointer-coarse:min-h-11";
const subscribeOnline = onlineManager.subscribe.bind(onlineManager);
const isOnline = () => onlineManager.isOnline();

function PauseDetails({ pause }: { pause: DispatchPause }) {
  const { reason, end } = useDispatchPauseDetails(pause);
  return <span className="wrap-anywhere">{end}{reason ? <> · {reason}</> : null}</span>;
}

export function AgentRunsSection({ workspace, viewerId, canManage }: {
  workspace: Pick<Workspace, "id" | "settings">;
  viewerId: string;
  canManage: boolean;
}) {
  const { t } = useT("settings");
  const { t: common } = useT("common");
  const pause = useDispatchPause(workspace.settings);
  const pauseAction = useDispatchPauseAction(workspace.id);
  const formId = useId();
  const controlsId = useId();
  const opener = useRef<HTMLButtonElement>(null);
  const cancel = useRef<HTMLButtonElement>(null);
  const writing = useRef(false);
  const [panel, setPanel] = useState<{ intent: StopIntent; showChoices: boolean } | null>(null);
  const [choice, setChoice] = useState<Choice>("pause");
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState("");
  const status = useQuery({
    queryKey: ["workspace-stop", workspace.id, viewerId, canManage],
    queryFn: async ({ signal }) => {
      const state = await api.getWorkspaceStop(workspace.id, signal);
      if (state === null) throw new Error("Invalid workspace Stop status");
      return state;
    },
    staleTime: 0,
    refetchInterval: 15_000,
    retry: false,
  });
  const state = status.data;
  const stopped = state?.stopped;
  const offline = !useSyncExternalStore(subscribeOnline, isOnline, () => true);
  const statusError = offline ? t(($) => $.workspace_stop.offline)
    : status.isError ? t(($) => $.workspace_stop.load_failed) : "";
  const disabled = !canManage || !state || Boolean(statusError) || busy;

  function closePanel() {
    setPanel(null);
    setFailure("");
    opener.current?.focus();
  }

  function openPanel() {
    if (!state || disabled) return;
    const showChoices = !state.stopped && !pause;
    setChoice(showChoices ? "pause" : "stop");
    setPanel({ intent: { stopped: !state.stopped, revision: state.revision }, showChoices });
    setFailure("");
  }

  async function savePause(input: DispatchPauseInput | null) {
    if (disabled || writing.current || stopped || (input === null ? !pause : Boolean(pause))) return;
    writing.current = true;
    setBusy(true);
    setFailure("");
    try {
      if (await pauseAction.run(input)) closePanel();
      else setFailure(t(($) => $.dispatch_pause.toast_failed));
    } finally {
      writing.current = false;
      setBusy(false);
    }
  }

  async function saveStop() {
    if (!panel || disabled || writing.current) return;
    if (!passkeysUsable()) {
      setFailure(t(($) => $.workspace_stop.passkey_unavailable));
      return;
    }
    writing.current = true;
    cancel.current?.focus();
    setBusy(true);
    setFailure("");
    try {
      const { intent } = panel;
      const { ceremony, options } = await api.beginWorkspaceStop(workspace.id, intent);
      const credential = await getPasskey(options);
      await api.confirmWorkspaceStop(workspace.id, intent, { method: "passkey", ceremony, credential });
      await status.refetch();
      closePanel();
    } catch (error) {
      const dismissed = isPasskeyPromptDismissed(error);
      setFailure(dismissed
        ? t(($) => $.agent_runs.passkey_cancelled)
        : errorCode(error) === "passkey_not_registered"
          ? t(($) => $.workspace_stop.passkey_required)
          : t(($) => $.workspace_stop.save_failed));
      if (!dismissed) void status.refetch();
    } finally {
      writing.current = false;
      setBusy(false);
    }
  }

  const label = !state
    ? statusError || t(($) => $.workspace_stop.loading)
    : stopped ? t(($) => $.agent_runs.stopped)
      : pause ? t(($) => $.agent_runs.paused) : t(($) => $.agent_runs.running);
  const description = stopped ? t(($) => $.workspace_stop.blocked)
    : pause ? <PauseDetails pause={pause} /> : state ? t(($) => $.agent_runs.running_hint) : null;
  const openLabel = stopped ? t(($) => $.agent_runs.allow)
    : pause ? t(($) => $.agent_runs.stop_open) : t(($) => $.agent_runs.open);
  const choices = [
    { value: "pause" as const, label: t(($) => $.agent_runs.pause), hint: t(($) => $.agent_runs.pause_hint) },
    { value: "stop" as const, label: t(($) => $.agent_runs.stop), hint: t(($) => $.workspace_stop.blocked) },
  ];

  return (
    <SettingsSection anchor="agent-runs" title={t(($) => $.agent_runs.title)}>
      <SettingsCard>
        <div data-settings-anchor="workspace-stop">
          <div data-settings-anchor="dispatch-pause">
            <SettingsRow
              label={<span role="status">{label}</span>}
              description={description}
            >
              <div className="flex flex-wrap gap-2">
                {canManage && statusError ? (
                  <Button variant="outline" size="sm" className={actionClass}
                    disabled={offline || status.isFetching} onClick={() => void status.refetch()}>
                    {t(($) => $.workspace_stop.retry)}
                  </Button>
                ) : null}
                {canManage && state ? (
                  <Button ref={opener} variant="outline" size="sm" className={actionClass}
                    disabled={Boolean(statusError)} aria-disabled={busy || undefined}
                    aria-expanded={panel !== null} aria-controls={panel ? controlsId : undefined}
                    onClick={() => { if (busy) return; if (panel) closePanel(); else openPanel(); }}>
                    {openLabel}
                  </Button>
                ) : null}
                {canManage && pause && !stopped && !panel ? (
                  <Button variant="outline" size="sm" className={actionClass} disabled={disabled}
                    onClick={() => void savePause(null)}>{t(($) => $.dispatch_pause.resume)}</Button>
                ) : null}
              </div>
            </SettingsRow>
          </div>
        </div>
        {state && statusError ? <p role="alert" className="px-4 pb-3 text-caption text-destructive">{statusError}</p> : null}
        {!canManage ? <p className="px-4 pb-3 text-caption text-muted-foreground">{t(($) => $.workspace_stop.read_only)}</p> : null}
        {stopped && pause ? (
          <p className="px-4 pb-3 text-caption text-muted-foreground">
            {t(($) => $.agent_runs.pause_kept)} <PauseDetails pause={pause} />
          </p>
        ) : null}
        {stopped && canManage ? (
          <div className="space-y-1 px-4 pb-3 text-caption">
            <h4 className="font-medium">{t(($) => $.workspace_stop.ending)}</h4>
            {state.runs.length ? (
              <ul className="space-y-1">
                {state.runs.map((run) => (
                  <li key={run.id} className="wrap-anywhere">
                    {run.title}{run.agent ? <span className="block text-muted-foreground">{run.agent}</span> : null}
                  </li>
                ))}
              </ul>
            ) : <p className="text-muted-foreground">{t(($) => $.workspace_stop.empty)}</p>}
          </div>
        ) : null}
        <Collapsible open={panel !== null}>
          <CollapsibleContent id={controlsId} role="region" aria-label={t(($) => $.agent_runs.open)} onKeyDown={(event) => {
            if (event.key === "Escape" && !writing.current && !event.defaultPrevented) {
              event.stopPropagation();
              closePanel();
            }
          }}>
            <div className="space-y-3 border-t border-surface-border px-4 py-3">
              {panel?.showChoices ? (
                <fieldset className="grid gap-2 sm:grid-cols-2" disabled={busy}>
                  <legend className="sr-only">{t(($) => $.agent_runs.open)}</legend>
                  {choices.map((option) => (
                    <label key={option.value} className="flex cursor-pointer items-start gap-2 rounded-md border border-surface-border p-3 text-body has-checked:bg-muted">
                      <input type="radio" name={formId} value={option.value}
                        className="mt-1 accent-primary"
                        autoFocus={choice === option.value}
                        checked={choice === option.value}
                        onChange={() => setChoice(option.value)} />
                      <span>{option.label}<span className="block text-caption text-muted-foreground">{option.hint}</span></span>
                    </label>
                  ))}
                </fieldset>
              ) : null}
              {choice === "pause" ? (
                <PauseFields formId={formId} disabled={disabled} onSave={(value) => void savePause(value)} />
              ) : (
                <p className="text-caption text-muted-foreground">
                  {panel?.intent.stopped
                    ? <>{!panel.showChoices ? <>{t(($) => $.workspace_stop.blocked)} </> : null}{t(($) => $.agent_runs.stop_hint)}</>
                    : t(($) => $.agent_runs.allow_hint)}
                  {pause ? <> {t(($) => $.agent_runs.pause_kept)}</> : null}
                </p>
              )}
              {busy && choice === "stop" ? <p role="status" className="text-caption">{t(($) => $.workspace_stop.verifying)}</p> : null}
              {failure ? <p role="alert" className="text-caption text-destructive">{failure}</p> : null}
              <div className="flex flex-wrap justify-end gap-2">
                <Button ref={cancel} autoFocus={!panel?.showChoices} variant="outline" size="sm"
                  className={actionClass} aria-disabled={busy || undefined}
                  onClick={() => { if (!writing.current) closePanel(); }}>
                  {common(($) => $.cancel)}
                </Button>
                {choice === "pause" ? (
                  <Button type="submit" form={formId} size="sm" className={actionClass} disabled={disabled || stopped || Boolean(pause)}>
                    {t(($) => $.agent_runs.pause)}
                  </Button>
                ) : (
                  <Button size="sm" disabled={disabled}
                    variant={panel?.intent.stopped ? "destructive" : "default"}
                    className={panel?.intent.stopped ? `${actionClass} bg-destructive text-background hover:bg-destructive/90 dark:hover:bg-destructive/90` : actionClass} onClick={() => void saveStop()}>
                    {panel?.intent.stopped ? t(($) => $.agent_runs.stop_confirm) : t(($) => $.agent_runs.allow)}
                  </Button>
                )}
              </div>
            </div>
          </CollapsibleContent>
        </Collapsible>
        {!panel && failure ? <p role="alert" className="px-4 pb-3 text-caption text-destructive">{failure}</p> : null}
      </SettingsCard>
    </SettingsSection>
  );
}
