import { z } from "zod";
import type { AgentRuntime } from "../types";

export const RuntimeQueueWaitSchema = z.object({
  machine: z.string().min(1),
  version: z.string().optional(),
  reason: z.enum(["low_disk", "low_memory", "update_hold", "paused", "offline", "busy", "quota", "agent_busy", "unknown", "old_daemon"]),
  since: z.string().optional(),
  last_claim: z.string().optional(),
  waiting: z.number().int().nonnegative(),
});
export type RuntimeQueueWait = z.infer<typeof RuntimeQueueWaitSchema>;

export const AgentRuntimeSchema = z.object({
  id: z.string(),
  workspace_id: z.string(),
  daemon_id: z.string().nullable().catch(null),
  name: z.string().catch(""),
  custom_name: z.string().nullable().catch(null),
  runtime_mode: z.enum(["local", "cloud"]).catch("local"),
  provider: z.string().catch(""),
  launch_header: z.string().catch(""),
  status: z.enum(["online", "offline"]).catch("offline"),
  device_info: z.string().catch(""),
  metadata: z.record(z.string(), z.unknown()).catch({}),
  owner_id: z.string().nullable().catch(null),
  visibility: z.enum(["private", "public"]).catch("private"),
  shared_with: z.array(z.string().uuid()).catch([]),
  profile_id: z.string().nullable().catch(null),
  max_concurrent_tasks: z.number().int().nullable().catch(null),
  paused_at: z.string().nullable().catch(null),
  pause_reason: z.string().nullable().catch(null),
  daemon_slots: z
    .object({
      max: z.number().int(),
      active: z.number().int(),
      pending_max: z.number().int().optional(),
      claim_pause_reported: z.boolean().optional().catch(undefined),
      claims_paused_reason: z.string().optional().catch(undefined),
      claims_paused_since: z.string().optional().catch(undefined),
    })
    .optional()
    .catch(undefined),
  machine_queue_wait: RuntimeQueueWaitSchema.optional().catch(undefined),
  last_seen_at: z.string().nullable().catch(null),
  created_at: z.string().catch(""),
  updated_at: z.string().catch(""),
}).loose();

export const EMPTY_RUNTIME: AgentRuntime = {
  id: "",
  workspace_id: "",
  daemon_id: null,
  name: "",
  runtime_mode: "local",
  provider: "",
  launch_header: "",
  status: "offline",
  device_info: "",
  metadata: {},
  owner_id: null,
  visibility: "private",
  shared_with: [],
  last_seen_at: null,
  created_at: "",
  updated_at: "",
};
