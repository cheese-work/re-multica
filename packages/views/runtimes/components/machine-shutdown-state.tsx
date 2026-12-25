"use client";

import { useQuery } from "@tanstack/react-query";
import { machineShutdownStateOptions } from "@multica/core/runtimes/queries";
import { useT } from "../../i18n";

/**
 * How many runs are going and, once the machine is paused, whether it can be
 * shut down. It says "safe" only on a current answer from the server: the
 * browser's own run list hides private agents and other workspaces.
 */
export function MachineShutdownState({
  wsId,
  runtimeId,
  paused,
}: {
  wsId: string;
  runtimeId: string;
  paused: boolean;
}) {
  const { t } = useT("runtimes");
  const { data, isError, isPending, fetchStatus } = useQuery(machineShutdownStateOptions(wsId, runtimeId));
  if (isPending && fetchStatus === "fetching") return null;
  // "paused" is a browser with no network: the last answer may be out of date.
  if (isError || !data || fetchStatus === "paused") {
    return paused ? <p role="status">{t(($) => $.machine.shutdown.unknown)}</p> : null;
  }

  const running =
    data.running > 0 ? t(($) => $.machine.shutdown.running, { count: data.running }) : null;
  if (!paused) return running && <p className="text-muted-foreground">{running}</p>;

  const safe = data.running === 0 && !data.taking_work && !data.elsewhere;
  const verdict = data.running > 0
    ? t(($) => $.machine.shutdown.wait)
    : data.taking_work
      ? t(($) => $.machine.shutdown.taking_work)
      : data.elsewhere
        ? t(($) => $.machine.shutdown.elsewhere)
        : t(($) => $.machine.shutdown.safe);
  return (
    <p role="status" className="font-medium">
      <span className={safe ? "text-success" : "text-warning"}>{verdict}</span> {running}
    </p>
  );
}
