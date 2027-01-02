"use client";

import { useState } from "react";
import type { DispatchPauseInput } from "@multica/core/workspace/dispatch-pause";
import { Input } from "@multica/ui/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@multica/ui/components/ui/select";
import { useT } from "../../i18n";
import { SettingsRow } from "./settings-layout";

const ENDS = ["resume", "1h", "4h", "tomorrow"] as const;
type End = (typeof ENDS)[number];

const HOUR_MS = 60 * 60 * 1000;

/** When a pause chosen now ends; "tomorrow" is 09:00 the next day, local time. */
export function pauseEnd(end: End, now = new Date()): Date | null {
  if (end === "resume") return null;
  if (end === "tomorrow") return new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 9);
  return new Date(now.getTime() + (end === "1h" ? 1 : 4) * HOUR_MS);
}

export function PauseFields({ formId, disabled, onSave }: {
  formId: string;
  disabled: boolean;
  onSave: (pause: DispatchPauseInput) => void;
}) {
  const { t } = useT("settings");
  const [reason, setReason] = useState("");
  const [end, setEnd] = useState<End>("resume");
  const items = ENDS.map((value) => ({ value, label: t(($) => $.dispatch_pause.ends[value]) }));
  return (
    <form
      id={formId}
      onSubmit={(event) => {
        event.preventDefault();
        if (!disabled) onSave({ reason, until: pauseEnd(end) });
      }}
    >
      <SettingsRow label={t(($) => $.dispatch_pause.reason_label)} size="text">
        <Input
          aria-label={t(($) => $.dispatch_pause.reason_label)}
          placeholder={t(($) => $.dispatch_pause.reason_placeholder)}
          disabled={disabled}
          className="text-base sm:text-body"
          maxLength={200}
          value={reason}
          onChange={(event) => setReason(event.target.value)}
        />
      </SettingsRow>
      <SettingsRow label={t(($) => $.dispatch_pause.end_label)} size="text">
        <Select disabled={disabled} items={items} value={end} onValueChange={(value) => setEnd(value as End)}>
          <SelectTrigger className="w-full text-base sm:text-body" aria-label={t(($) => $.dispatch_pause.end_label)}>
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
    </form>
  );
}
