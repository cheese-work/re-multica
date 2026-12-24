"use client";

import { useCallback, useState } from "react";
import type { RuntimeOrderEntry } from "@multica/core/agents/runtime-order";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { Textarea } from "@multica/ui/components/ui/textarea";
import { HelpPopover } from "../../../common/help-popover";
import { useT } from "../../../i18n";
import { SettingsCard, SettingsRow } from "../../../settings/components/settings-layout";
import { ModelPicker } from "../inspector/model-picker";
import { ServiceTierSettingField } from "../inspector/service-tier-setting-field";
import { ThinkingSettingField } from "../inspector/thinking-prop-row";
import { useExecutionControls } from "../inspector/use-execution-controls";

/** The settings an agent uses on one runtime of its order. */
export function RuntimeOrderEntryDialog({
  agent,
  entry,
  label,
  runtimes,
  currentUserId,
  onChange,
  onClose,
}: {
  agent: Agent;
  entry: RuntimeOrderEntry;
  label: string;
  runtimes: AgentRuntime[];
  currentUserId: string | null;
  onChange: (entry: RuntimeOrderEntry) => void;
  onClose: () => void;
}) {
  const { t } = useT("agents");
  const [value, setValue] = useState(entry);
  const [args, setArgs] = useState(entry.custom_args.join("\n"));
  const update = useCallback(async (data: Record<string, unknown>) => {
    setValue((old) => ({ ...old, ...(data as Partial<RuntimeOrderEntry>) }));
  }, []);
  const runtime = runtimes.find((r) => r.id === entry.runtime_id) ?? null;
  // The agent as it would be on this runtime, so a model change here follows
  // the same rules as on the agent itself.
  const { canDiscoverRuntimeModels, changeModel } = useExecutionControls({
    agent: { ...agent, ...value },
    runtime,
    runtimes,
    currentUserId,
    update,
  });
  const field = {
    runtimeId: entry.runtime_id,
    runtimeOnline: canDiscoverRuntimeModels,
    provider: runtime?.provider ?? "",
    model: value.model,
    canEdit: true,
  };

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t(($) => $.runtime_order.settings_title, { name: label })}</DialogTitle>
          <DialogDescription>{t(($) => $.runtime_order.settings_description)}</DialogDescription>
        </DialogHeader>
        <SettingsCard>
          <SettingsRow label={t(($) => $.inspector.prop_model)} size="select-wide">
            <ModelPicker
              variant="field"
              showLabel={false}
              runtimeId={entry.runtime_id}
              runtimeOnline={canDiscoverRuntimeModels}
              value={value.model}
              onChange={changeModel}
            />
          </SettingsRow>
          <ThinkingSettingField
            {...field}
            label={t(($) => $.inspector.prop_thinking)}
            value={value.thinking_level}
            onChange={(level) => update({ thinking_level: level })}
          />
          <ServiceTierSettingField
            {...field}
            label={t(($) => $.inspector.prop_speed)}
            value={value.service_tier}
            onChange={(tier) => update({ service_tier: tier })}
          />
          <SettingsRow
            align="start"
            size="select-wide"
            label={
              <span className="flex items-center gap-1">
                {t(($) => $.tabs.custom_args)}
                <HelpPopover label={t(($) => $.runtime_order.args_help_label)}>
                  <p>{t(($) => $.runtime_order.args_help_what)}</p>
                  <p>{t(($) => $.runtime_order.args_help_masked)}</p>
                </HelpPopover>
              </span>
            }
          >
            <Textarea
              rows={3}
              className="font-mono text-caption"
              aria-label={t(($) => $.tabs.custom_args)}
              value={args}
              onChange={(event) => setArgs(event.target.value)}
            />
          </SettingsRow>
        </SettingsCard>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t(($) => $.inspector.cancel)}
          </Button>
          <Button
            onClick={() => {
              onChange({ ...value, custom_args: args.split("\n").map((arg) => arg.trim()).filter(Boolean) });
              onClose();
            }}
          >
            {t(($) => $.runtime_order.settings_apply)}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
