"use client";

import type { AgentRuntime } from "@multica/core/types";
import { AlertTriangle, CircleHelp, GitBranch, ShieldCheck, Wrench } from "@multica/ui/icons";
import { runtimeDeviceName } from "./runtime-machines";
import { useT } from "../../i18n";

type Runtime = Pick<AgentRuntime, "metadata"> & { status: string };
type Entry = { runtime?: Runtime; name?: string };
const MAX_AGE_MS = 180_000;

function reading(runtime: Runtime | undefined, now: number): keyof typeof icons {
  const report = runtime?.metadata?.sandbox;
  if (runtime?.status !== "online" || !report || typeof report !== "object") return "unknown";
  if (!("observed_at_ms" in report) || typeof report.observed_at_ms !== "number" ||
      !Number.isFinite(report.observed_at_ms) || now - report.observed_at_ms > MAX_AGE_MS ||
      report.observed_at_ms > now + 15_000 || !("state" in report)) return "unknown";
  if (report.state === "on") return "on";
  if (report.state !== "off") return "unknown";
  return "host_maintenance" in report && report.host_maintenance === true ? "maintenance" : "off";
}

const icons = { on: ShieldCheck, off: AlertTriangle, maintenance: Wrench, unknown: CircleHelp };

export function useDaemonLabel() {
  const { t } = useT("runtimes");
  return (runtime: AgentRuntime) => {
    const custom = runtime.custom_name?.trim();
    if (custom) return custom;
    const report = runtime.metadata?.sandbox;
    if (report && typeof report === "object" && "state" in report) {
      if (report.state === "on") return t(($) => $.sandbox.daemon_sandbox);
      if (report.state === "off" && "host_maintenance" in report && report.host_maintenance === true) {
        return t(($) => $.sandbox.daemon_maintenance);
      }
    }
    return runtimeDeviceName(runtime) ?? runtime.name;
  };
}

export function SandboxReadings({
  entries,
  scope,
  recovery,
  explainUnknown,
  compact,
  phoneContext,
  now = Date.now(),
}: {
  entries: Entry[];
  scope: "agent" | "machine";
  recovery?: boolean;
  explainUnknown?: boolean;
  compact?: boolean;
  phoneContext?: string;
  now?: number;
}) {
  const { t } = useT("runtimes");
  const rows = (entries.length ? entries : [{}]).map((entry) => ({ ...entry, state: reading(entry.runtime, now) }));
  const mixed = rows.some((row) => row.state !== rows[0]?.state);
  const warning = rows.some((row) => row.state === "off");
  const labels = {
    on: scope === "machine" ? t(($) => $.sandbox.on) : t(($) => $.sandbox.inside),
    off: scope === "machine" ? t(($) => $.sandbox.off) : t(($) => $.sandbox.outside),
    maintenance: scope === "machine" ? t(($) => $.sandbox.maintenance_machine) : t(($) => $.sandbox.maintenance),
    unknown: explainUnknown ? t(($) => $.sandbox.unknown_recovery) : t(($) => $.sandbox.unknown),
  };
  if (compact) {
    const state = warning ? "off" : rows[0]!.state;
    const label = mixed && !warning ? t(($) => $.sandbox.mixed)
      : state === "maintenance" && scope === "machine" ? t(($) => $.sandbox.maintenance_compact)
      : labels[state];
    const Icon = mixed && !warning ? GitBranch : icons[state];
    return (
      <span aria-live="polite" className="flex min-w-0 items-center gap-1 text-caption font-normal leading-4 text-muted-foreground">
        <Icon aria-hidden="true" className={warning ? "size-3 shrink-0 text-warning" : "size-3 shrink-0"} />
        <span className={explainUnknown ? "whitespace-normal" : "truncate"} title={label}>
          <span className={warning ? "text-warning" : undefined}>{label}</span>
          {mixed && warning && <span>{` · ${t(($) => $.sandbox.mixed_compact)}`}</span>}
          {phoneContext && <span className="@2xl:hidden">{` · ${phoneContext}`}</span>}
        </span>
      </span>
    );
  }
  return (
    <span aria-live="polite" className="flex min-w-0 flex-col gap-0.5 whitespace-normal text-caption font-normal text-muted-foreground">
      {mixed && <span>{t(($) => $.sandbox.mixed)}</span>}
      {(mixed ? rows : rows.slice(0, 1)).map(({ name, state }, index) => {
        const Icon = icons[state];
        return (
          <span key={index} className={state === "off" ? "flex items-start gap-1 text-warning" : "flex items-start gap-1"}>
            <Icon aria-hidden="true" className="mt-0.5 size-3 shrink-0" />
            <span>{mixed && name ? name + " · " + labels[state] : labels[state]}</span>
          </span>
        );
      })}
      {recovery && warning && <span>{t(($) => $.sandbox.recovery)}</span>}
    </span>
  );
}
