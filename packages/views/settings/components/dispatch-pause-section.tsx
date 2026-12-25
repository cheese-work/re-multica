"use client";

import { useState } from "react";
import { useDispatchPause, type DispatchPause } from "@multica/core/workspace/dispatch-pause";
import type { Workspace } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@multica/ui/components/ui/select";
import { useT } from "../../i18n";
import { useDispatchPauseAction, useDispatchPauseDetails } from "../../workspace/dispatch-pause-text";
import { SettingsCard, SettingsRow, SettingsSection } from "./settings-layout";

const ENDS = ["resume", "1h", "4h", "tomorrow"] as const;
type End = (typeof ENDS)[number];

const HOUR_MS = 60 * 60 * 1000;

/** When a pause chosen now ends; "tomorrow" is 09:00 the next day, local time. */
export function pauseEnd(end: End, now = new Date()): Date | null {
  if (end === "resume") return null;
  if (end === "tomorrow") return new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 9);
  return new Date(now.getTime() + (end === "1h" ? 1 : 4) * HOUR_MS);
}

/** Settings > Workspace: pause and resume agent runs. */
export function DispatchPauseSection({ workspace, canManage }: { workspace: Workspace; canManage: boolean }) {
  const { t } = useT("settings");
  const pause = useDispatchPause(workspace.settings);
  if (!pause && !canManage) return null;
  return (
    <SettingsSection
      anchor="dispatch-pause"
      title={t(($) => $.dispatch_pause.title)}
      description={t(($) => $.dispatch_pause.description)}
    >
      <SettingsCard>
        {pause ? (
          <Paused wsId={workspace.id} pause={pause} canManage={canManage} />
        ) : (
          <PauseForm key={workspace.id} wsId={workspace.id} />
        )}
      </SettingsCard>
    </SettingsSection>
  );
}

function Paused({ wsId, pause, canManage }: { wsId: string; pause: DispatchPause; canManage: boolean }) {
  const { t } = useT("settings");
  const { run, isPending } = useDispatchPauseAction(wsId);
  const { reason, end } = useDispatchPauseDetails(pause);
  return (
    <SettingsRow
      label={t(($) => $.dispatch_pause.paused_title)}
      description={
        <>
          {reason ? <span className="block [overflow-wrap:anywhere]">{reason}</span> : null}
          <span className="block">{end}</span>
        </>
      }
    >
      {canManage ? (
        <Button size="sm" disabled={isPending} onClick={() => void run(null)}>
          {t(($) => $.dispatch_pause.resume)}
        </Button>
      ) : null}
    </SettingsRow>
  );
}

function PauseForm({ wsId }: { wsId: string }) {
  const { t } = useT("settings");
  const { run, isPending } = useDispatchPauseAction(wsId);
  const [reason, setReason] = useState("");
  const [end, setEnd] = useState<End>("resume");
  const items = ENDS.map((value) => ({ value, label: t(($) => $.dispatch_pause.ends[value]) }));
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        void run({ reason, until: pauseEnd(end) });
      }}
    >
      <SettingsRow label={t(($) => $.dispatch_pause.reason_label)} size="text">
        <Input
          aria-label={t(($) => $.dispatch_pause.reason_label)}
          placeholder={t(($) => $.dispatch_pause.reason_placeholder)}
          maxLength={200}
          value={reason}
          onChange={(event) => setReason(event.target.value)}
        />
      </SettingsRow>
      <SettingsRow label={t(($) => $.dispatch_pause.end_label)} size="text">
        <Select items={items} value={end} onValueChange={(value) => setEnd(value as End)}>
          <SelectTrigger className="w-full" aria-label={t(($) => $.dispatch_pause.end_label)}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {items.map((item) => (
              <SelectItem key={item.value} value={item.value}>
                {item.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </SettingsRow>
      <div className="flex justify-end px-4 py-3">
        <Button type="submit" size="sm" variant="outline" disabled={isPending}>
          {t(($) => $.dispatch_pause.pause)}
        </Button>
      </div>
    </form>
  );
}
