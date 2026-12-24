"use client";

import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { runtimeOrderOptions } from "@multica/core/agents/runtime-order";
import { useWorkspaceId } from "@multica/core/hooks";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { HelpPopover } from "../../../common/help-popover";
import { useT } from "../../../i18n";
import { buildRuntimeMachines, runtimeRowLabel } from "../../../runtimes/components/runtime-machines";
import {
  SettingsCard,
  SettingsSection,
} from "../../../settings/components/settings-layout";
import { RuntimeOrderRow } from "./runtime-order-row";
import { RuntimeOrderStatus } from "./runtime-order-status";

/** The runtimes an agent may use, best first, and why it last moved. */
export function RuntimeOrderTab({
  agent,
  runtimes,
  currentUserId,
}: {
  agent: Agent;
  runtimes: AgentRuntime[];
  currentUserId: string | null;
}) {
  const { t } = useT("agents");
  const wsId = useWorkspaceId();
  const { data: order, isError } = useQuery(runtimeOrderOptions(wsId, agent.id));
  const labels = useMemo(() => {
    const byId = new Map<string, string>();
    for (const machine of buildRuntimeMachines(runtimes, { now: Date.now(), currentUserId })) {
      for (const runtime of machine.runtimes) {
        const name = runtimeRowLabel(runtime, machine.title);
        byId.set(runtime.id, name === machine.title ? name : `${name} · ${machine.title}`);
      }
    }
    return byId;
  }, [runtimes, currentUserId]);
  const labelOf = (id: string | null) => (id && labels.get(id)) || t(($) => $.runtime_order.unknown_runtime);

  if (isError && !order) {
    return <p className="text-body text-muted-foreground">{t(($) => $.runtime_order.load_failed)}</p>;
  }
  if (!order) return null;

  const entries = order.entries;

  return (
    <div className="space-y-6">
      <RuntimeOrderStatus order={order} labelOf={labelOf} />
      <SettingsSection
        title={
          <span className="flex items-center gap-1">
            {t(($) => $.runtime_order.list_title)}
            <HelpPopover label={t(($) => $.runtime_order.help_label)}>
              <p>{t(($) => $.runtime_order.help_what)}</p>
              <p>{t(($) => $.runtime_order.help_when)}</p>
              <p>{t(($) => $.runtime_order.help_running)}</p>
              <p>{t(($) => $.runtime_order.help_folder)}</p>
            </HelpPopover>
          </span>
        }
      >
        <SettingsCard>
          {entries.length === 0 && (
            <p className="px-4 py-3 text-body text-muted-foreground">{t(($) => $.runtime_order.empty)}</p>
          )}
          {entries.map((entry, index) => (
            <RuntimeOrderRow
              key={entry.runtime_id}
              entry={entry}
              position={index + 1}
              label={labelOf(entry.runtime_id)}
              current={entry.runtime_id === agent.runtime_id}
            />
          ))}
        </SettingsCard>
      </SettingsSection>
    </div>
  );
}
