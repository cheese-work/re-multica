import { useQuery } from "@tanstack/react-query";
import { useCurrentWorkspace } from "@multica/core/paths";
import { daemonMirrorOptions } from "@multica/core/runtimes";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { SettingsCard, SettingsRow, SettingsSection } from "./settings-layout";

const TONE = {
  serving: "bg-success/10 text-success",
  not_configured: "",
  unavailable: "bg-destructive/10 text-destructive",
} as const;

/** Read-only summary of the server's pinned daemon build (RC-231). */
export function DaemonMirrorSection() {
  const { t } = useT("runtimes");
  const wsId = useCurrentWorkspace()?.id ?? "";
  const { data, isPending, isError, refetch } = useQuery({ ...daemonMirrorOptions(wsId), enabled: !!wsId });
  if (isPending || !wsId) return null;
  const state = isError || !data?.state ? "unavailable" : data.state;
  const serving = state === "serving" ? data : undefined;
  return (
    <SettingsSection
      title={t(($) => $.mirror.title)}
      action={
        <Badge variant="secondary" className={cn(TONE[state])} role="status">
          {t(($) => $.mirror.state[state])}
        </Badge>
      }
    >
      {serving ? (
        <SettingsCard>
          <SettingsRow label={t(($) => $.mirror.server_pin)}>
            <span className="font-mono">{serving.version}</span>
          </SettingsRow>
          <SettingsRow label={t(($) => $.mirror.source)}>
            <span className="font-mono">{serving.source}</span>
          </SettingsRow>
          <SettingsRow label={t(($) => $.mirror.targets)}>
            <span className="flex flex-wrap justify-end gap-x-3 font-mono">
              {serving.targets?.map((target) => <span key={target}>{target}</span>)}
            </span>
          </SettingsRow>
        </SettingsCard>
      ) : state === "unavailable" ? (
        <SettingsCard>
          <SettingsRow label={t(($) => $.mirror.unavailable_hint)}>
            <Button size="sm" variant="outline" onClick={() => void refetch()}>
              {t(($) => $.mirror.check_again)}
            </Button>
          </SettingsRow>
        </SettingsCard>
      ) : null}
    </SettingsSection>
  );
}
