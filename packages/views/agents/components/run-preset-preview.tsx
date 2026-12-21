"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@multica/core/api";
import {
  RUN_PRESET_WORK,
  runPresetPreviewOptions,
  type RunPresetOption,
  type RunPresetWork,
} from "@multica/core/agents";
import { Badge } from "@multica/ui/components/ui/badge";
import { Tabs, TabsList, TabsTrigger } from "@multica/ui/components/ui/tabs";
import { useT } from "../../i18n";

// Server reason codes mapped to one explanation each; unknown codes fall back.
const REASONS = {
  not_offered: "not_offered",
  routine_only: "routine_only",
  protected_deep_only: "protected_deep_only",
  runtime_mismatch: "runtime_mismatch",
  policy_mismatch: "policy",
  server_policy: "policy",
  catalog_unreported: "catalog_unreported",
  model_unavailable: "model",
  model_unsupported: "model",
  effort_unsupported: "effort",
  quality_evidence_missing: "evidence",
  quality_evidence_invalid: "evidence",
  quality_stopped: "stopped",
  first_pass_below_floor: "first_pass",
  reopen_above_ceiling: "reopen",
} as const;

const reasonKey = (reason: string) =>
  Object.hasOwn(REASONS, reason) ? REASONS[reason as keyof typeof REASONS] : "unknown";

const TIER_LABELS: Record<string, string> = { eco: "Eco", balanced: "Balanced", deep: "Deep" };

const join = (parts: unknown[]) => parts.filter(Boolean).join(" · ") || "—";

/**
 * Read-only comparison of an agent's opt-in Eco / Balanced / Deep settings on
 * its own runtime. It selects and saves nothing, and renders nothing when the
 * agent has no preset policy (the server answers 404).
 */
export function RunPresetPreview({ agentId, wsId }: { agentId: string; wsId: string }) {
  const { t } = useT("agents");
  const [work, setWork] = useState<RunPresetWork>("routine");
  const { data, error } = useQuery(runPresetPreviewOptions(wsId, agentId, work));
  if ((error instanceof ApiError && error.status === 404) || (!data && !error)) return null;

  return (
    <section className="flex flex-col gap-3" aria-labelledby="run-preset-preview-title">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 id="run-preset-preview-title" className="text-label font-medium">
            {t(($) => $.run_presets.title)}
          </h3>
          <p className="text-caption text-muted-foreground">{t(($) => $.run_presets.read_only)}</p>
        </div>
        <Tabs value={work} onValueChange={(value) => setWork(value as RunPresetWork)}>
          <TabsList aria-label={t(($) => $.run_presets.work_label)}>
            {RUN_PRESET_WORK.map((w) => (
              <TabsTrigger key={w} value={w}>
                {t(($) => $.run_presets.work[w])}
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>
      </div>
      {error || !data ? (
        <p role="alert" className="text-body text-destructive">
          {t(($) => $.run_presets.load_failed)}
        </p>
      ) : (
        <>
          <p className="text-caption text-muted-foreground">
            {t(($) => $.run_presets.current, {
              settings: join([data.current.model, data.current.effort]),
              revision: data.policy_revision,
            })}
          </p>
          <div className="grid gap-2 sm:grid-cols-3">
            {data.options.map((option) => (
              <TierCard key={option.tier} option={option} />
            ))}
          </div>
        </>
      )}
    </section>
  );
}

function TierCard({ option }: { option: RunPresetOption }) {
  const { t } = useT("agents");
  const label = TIER_LABELS[option.tier] ?? option.tier;
  const { timeout_seconds: timeout, max_total_tokens: tokens } = option.limits;
  const limits = [
    timeout && t(($) => $.run_presets.timeout, { seconds: timeout }),
    tokens && t(($) => $.run_presets.tokens, { tokens: tokens.toLocaleString() }),
  ];
  return (
    <div role="group" aria-label={label} className="flex min-w-0 flex-col gap-1.5 rounded-md border p-3 text-caption">
      <div className="flex items-center justify-between gap-2">
        <span className="text-label font-medium">{label}</span>
        <Badge variant={option.state === "available" ? "secondary" : "outline"}>
          {t(($) => $.run_presets.state[option.state])}
        </Badge>
      </div>
      <p className="truncate">{join([option.model, option.effort])}</p>
      <div className="flex flex-col gap-1 text-muted-foreground">
        {option.source && <p>{t(($) => $.run_presets.source, { revision: option.source })}</p>}
        {option.servers && (
          <p>{t(($) => $.run_presets.servers, { servers: option.servers.map((s) => `${s.id} · ${s.mode}`).join(", ") || "—" })}</p>
        )}
        {(timeout || tokens) && <p>{join(limits)}</p>}
        {option.state !== "available" && <p>{t(($) => $.run_presets.reason[reasonKey(option.reason)])}</p>}
      </div>
    </div>
  );
}
