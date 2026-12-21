import { queryOptions } from "@tanstack/react-query";
import { z } from "zod";
import { api } from "../api";
import { parseWithFallback } from "../api/schema";

export const RUN_PRESET_WORK = ["routine", "standard", "protected"] as const;
export type RunPresetWork = (typeof RUN_PRESET_WORK)[number];

// Lenient: an unknown state reads as unavailable, so a newer server can never
// make an installed client show a tier as usable.
const RunPresetOptionSchema = z.object({
  tier: z.string(),
  state: z.enum(["available", "unavailable", "unsupported", "locked"]).catch("unavailable"),
  reason: z.string().catch("").default(""),
  model: z.string().catch(""),
  effort: z.string().catch(""),
  source: z.string().catch(""),
  servers: z.array(z.object({ id: z.string(), mode: z.string() })).nullable().catch(null),
  limits: z.object({ timeout_seconds: z.number().optional(), max_total_tokens: z.number().optional() }).catch({}),
});

const RunPresetPreviewSchema = z.object({
  policy_revision: z.string(),
  runtime_id: z.string(),
  current: z.object({ model: z.string().catch(""), effort: z.string().catch("") }),
  options: z.array(RunPresetOptionSchema),
});

export type RunPresetOption = z.infer<typeof RunPresetOptionSchema>;
export type RunPresetPreview = z.infer<typeof RunPresetPreviewSchema>;

export function parseRunPresetPreview(raw: unknown): RunPresetPreview {
  const endpoint = "GET /api/agents/{id}/run-presets";
  const parsed = parseWithFallback<RunPresetPreview | null>(raw, RunPresetPreviewSchema, null, { endpoint });
  if (parsed === null) throw new Error(`Malformed response from ${endpoint}`);
  return parsed;
}

// Read-only. The server answers 404 when the agent has no opt-in policy.
export function runPresetPreviewOptions(wsId: string, agentId: string, work: RunPresetWork) {
  return queryOptions({
    queryKey: ["workspaces", wsId, "agents", agentId, "run-presets", work] as const,
    queryFn: async () => parseRunPresetPreview(await api.previewAgentRunPresets(agentId, work)),
    retry: false,
  });
}
