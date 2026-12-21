import type { ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import {
  daemonMirrorOptions,
  mirrorMachineStatus,
  type DaemonMirrorSummary,
  type MirrorMachineStatus,
} from "@multica/core/runtimes";
import { Badge } from "@multica/ui/components/ui/badge";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import type { RuntimeMachine } from "./runtime-machines";

const TONE: Partial<Record<MirrorMachineStatus, string>> = {
  up_to_date: "bg-success/10 text-success",
  stale: "bg-warning/10 text-warning",
};

export function machineMirrorStatus(
  machine: RuntimeMachine,
  mirror: DaemonMirrorSummary | undefined,
): MirrorMachineStatus | null {
  if (machine.mode !== "local" || machine.updateSource !== "server") return null;
  if (mirror?.state !== "serving" || !mirror.version) return null;
  return mirrorMachineStatus(machine.cliVersion, mirror.version, machine.health === "online");
}

export function useMachineMirror(machine: RuntimeMachine) {
  const { data, isError } = useQuery(daemonMirrorOptions(useWorkspaceId()));
  // A failed refresh keeps the old pin in data; never compare against it.
  const mirror: DaemonMirrorSummary | undefined = isError ? { state: "unavailable" } : data;
  return { mirror, status: machineMirrorStatus(machine, mirror) };
}

export function MirrorStatusBadge({ status }: { status: MirrorMachineStatus }) {
  const { t } = useT("runtimes");
  return (
    <Badge variant="secondary" className={cn("shrink-0", TONE[status])}>
      {t(($) => $.mirror.status[status])}
    </Badge>
  );
}

/** Runtimes list: the version status in place of the health label, else the fallback. */
export function MachineMirrorBadge({ machine, fallback }: { machine: RuntimeMachine; fallback: ReactNode }) {
  const { status } = useMachineMirror(machine);
  return status ? <MirrorStatusBadge status={status} /> : fallback;
}

/** Machine detail: installed build against the server pin. Status only, no update action. */
export function MachineMirrorStatus({ machine }: { machine: RuntimeMachine }) {
  const { t } = useT("runtimes");
  const { mirror, status } = useMachineMirror(machine);
  if (machine.mode !== "local" || machine.updateSource !== "server") return null;
  const pin =
    mirror?.state === "serving" ? mirror.version : mirror && t(($) => $.mirror.state[mirror.state]);
  return (
    <div className="grid grid-cols-1 gap-2">
      <div className="flex flex-wrap items-start gap-x-6 gap-y-2">
        <div className="min-w-0 flex-1 basis-40">
          <div className="text-muted-foreground">
            {machine.health === "online"
              ? t(($) => $.mirror.installed)
              : t(($) => $.mirror.last_report)}
          </div>
          <div className="truncate font-mono">{machine.cliVersion ?? "—"}</div>
        </div>
        <div className="min-w-0 flex-1 basis-40">
          <div className="text-muted-foreground">{t(($) => $.mirror.server_pin)}</div>
          <div className="truncate font-mono">{pin ?? "—"}</div>
        </div>
        {status && <MirrorStatusBadge status={status} />}
      </div>
      {status === "stale" && <p className="text-muted-foreground">{t(($) => $.mirror.stale_hint)}</p>}
    </div>
  );
}
