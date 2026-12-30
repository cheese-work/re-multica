"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, errorCode } from "@multica/core/api";
import type { Workspace } from "@multica/core/types";
import { OctagonXIcon } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@multica/ui/components/ui/alert-dialog";
import { getPasskey, isPasskeyPromptDismissed, passkeysUsable } from "../../auth/passkey";
import { useT } from "../../i18n";
import { SettingsCard, SettingsSection } from "./settings-layout";

type StopIntent = Parameters<typeof api.beginWorkspaceStop>[1];

export function WorkspaceStopSection({ workspace, viewerId, canManage }: {
  workspace: Pick<Workspace, "id" | "name">;
  viewerId: string;
  canManage: boolean;
}) {
  const { t } = useT("settings");
  const { t: common } = useT("common");
  const [intent, setIntent] = useState<StopIntent | null>(null);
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
  const offline = status.fetchStatus === "paused";
  const statusError = offline ? t(($) => $.workspace_stop.offline)
    : status.isError ? t(($) => $.workspace_stop.load_failed) : "";
  const action = (turnOn: boolean) => turnOn
    ? t(($) => $.workspace_stop.turn_on)
    : t(($) => $.workspace_stop.turn_off);

  async function confirm() {
    if (!intent || busy) return;
    if (!passkeysUsable()) {
      setFailure(t(($) => $.workspace_stop.passkey_unavailable));
      setIntent(null);
      return;
    }
    setBusy(true);
    setFailure("");
    try {
      const { ceremony, options } = await api.beginWorkspaceStop(workspace.id, intent);
      const credential = await getPasskey(options);
      await api.confirmWorkspaceStop(workspace.id, intent, { method: "passkey", ceremony, credential });
      void status.refetch();
    } catch (error) {
      if (!isPasskeyPromptDismissed(error)) {
        setFailure(errorCode(error) === "passkey_not_registered"
          ? t(($) => $.workspace_stop.passkey_required)
          : t(($) => $.workspace_stop.save_failed));
      }
    } finally {
      setBusy(false);
      setIntent(null);
    }
  }

  return (
    <SettingsSection anchor="workspace-stop" title={t(($) => $.workspace_stop.title)}>
      <SettingsCard>
        <div className="space-y-3 px-4 py-3">
          <div role="status" className="space-y-1">
            {state ? (
              <p className="flex items-center gap-2 text-body font-medium">
                {stopped ? <OctagonXIcon aria-hidden className="size-5 text-destructive" /> : null}
                {stopped ? t(($) => $.workspace_stop.on) : t(($) => $.workspace_stop.off)}
              </p>
            ) : statusError ? null : <p>{t(($) => $.workspace_stop.loading)}</p>}
            {stopped ? <p className="text-caption text-muted-foreground">{t(($) => $.workspace_stop.blocked)}</p> : null}
          </div>
          {!canManage ? <p className="text-caption text-muted-foreground">{t(($) => $.workspace_stop.read_only)}</p> : null}
          {state?.stopped && canManage ? (
            <div aria-live="polite" className="space-y-1 text-caption">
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
          {failure || statusError ? (
            <div className="space-y-2">
              <p role="alert" className="text-caption text-destructive">{statusError || failure}</p>
              <Button variant="outline" className="min-h-11" disabled={status.isFetching} onClick={() => {
                setFailure("");
                void status.refetch();
              }}>{offline ? t(($) => $.workspace_stop.retry) : t(($) => $.workspace_stop.refresh)}</Button>
            </div>
          ) : null}
          {canManage && state ? (
            <AlertDialog open={intent !== null} onOpenChange={(open) => {
              if (!busy) setIntent(open ? { stopped: !state.stopped, revision: state.revision } : null);
            }}>
              <AlertDialogTrigger
                disabled={Boolean(statusError)}
                render={<Button variant={stopped ? "outline" : "destructive"} className="min-h-11 w-full sm:w-auto" />}
              >{action(!stopped)}</AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>{action(intent?.stopped ?? !stopped)}</AlertDialogTitle>
                  <AlertDialogDescription>
                    {intent?.stopped
                      ? t(($) => $.workspace_stop.confirm_on, { workspace: workspace.name })
                      : t(($) => $.workspace_stop.confirm_off, { workspace: workspace.name })}
                  </AlertDialogDescription>
                </AlertDialogHeader>
                {busy ? <p role="status">{t(($) => $.workspace_stop.verifying)}</p> : null}
                <AlertDialogFooter>
                  <AlertDialogCancel className="min-h-11" disabled={busy}>{common(($) => $.cancel)}</AlertDialogCancel>
                  <Button className="min-h-11" disabled={busy || Boolean(statusError)} onClick={() => void confirm()}>
                    {t(($) => $.workspace_stop.passkey)}
                  </Button>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : null}
        </div>
      </SettingsCard>
    </SettingsSection>
  );
}
