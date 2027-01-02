"use client";

import type { AgentTask } from "@multica/core/types";
import { AlertTriangle, CircleHelp, ShieldCheck, Wrench } from "@multica/ui/icons";
import { useT } from "../i18n";

export function useRunSandboxLabel() {
  const { t } = useT("runtimes");
  return t(($) => $.sandbox.at_start);
}

export function RunSandboxReading({ launch }: { launch: AgentTask["sandbox_launch"] }) {
  const { t } = useT("runtimes");
  const off = launch?.state === "off" && !launch.host_maintenance;
  const Icon = launch?.state === "on" ? ShieldCheck : off ? AlertTriangle
    : launch?.state === "off" ? Wrench : CircleHelp;
  const label = launch?.state === "on" ? t(($) => $.sandbox.inside)
    : off ? t(($) => $.sandbox.outside)
    : launch?.state === "off" ? t(($) => $.sandbox.maintenance)
    : t(($) => $.sandbox.launch_unknown);
  return (
    <span className={off ? "inline-flex items-start gap-1 text-warning" : "inline-flex items-start gap-1"}>
      <Icon aria-hidden="true" className="mt-0.5 size-3 shrink-0" />
      <span>{label}</span>
    </span>
  );
}
