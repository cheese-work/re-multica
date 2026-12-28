"use client";

import { listedRuntimeOrder, type RuntimeOrder } from "@multica/core/agents/runtime-order";
import { runtimeDisplayLabel } from "@multica/core/runtimes";
import type { Agent, AgentRuntime } from "@multica/core/types";
import { useT } from "../../i18n";
import { useListedOrder } from "./agent-runtime-place";
import { SandboxReadings } from "../../runtimes/components/sandbox-reading";

export function AgentSandboxReading({
  agent,
  runtimes,
  order = listedRuntimeOrder(agent),
  phoneContext,
}: {
  agent: Agent;
  runtimes: ReadonlyMap<string, AgentRuntime>;
  order?: RuntimeOrder;
  phoneContext?: string;
}) {
  const { t } = useT("agents");
  const ids = new Set([agent.runtime_id, ...(order?.entries.map((entry) => entry.runtime_id) ?? [])]);
  const entries = [...ids].map((id) => {
    const runtime = runtimes.get(id);
    return { runtime, name: runtime ? runtimeDisplayLabel(runtime) : t(($) => $.runtime_order.unknown_runtime) };
  });
  // An older or restricted list response may omit the order entirely.
  if (!order) entries.push({ runtime: undefined, name: t(($) => $.runtime_order.unknown_runtime) });
  return <SandboxReadings scope="agent" entries={entries} compact={phoneContext !== undefined} phoneContext={phoneContext} />;
}

export function AgentDetailSandboxReading({ agent, runtimes }: { agent: Agent; runtimes: AgentRuntime[] }) {
  const order = useListedOrder(agent);
  return <AgentSandboxReading agent={agent} order={order} runtimes={new Map(runtimes.map((runtime) => [runtime.id, runtime]))} />;
}
