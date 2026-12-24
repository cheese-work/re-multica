import { z } from "zod";

const RuntimeOrderEntrySchema = z.object({
  runtime_id: z.string(),
  model: z.string().catch(""),
  thinking_level: z.string().catch(""),
  service_tier: z.string().catch(""),
  /** Credential values are masked; sending a masked value back keeps it. */
  custom_args: z.array(z.string()).catch([]),
  /** Why the entry cannot take work now; "" when it can. Open set. */
  blocked: z.string().catch(""),
  /** When `blocked` last changed. */
  since: z.string().catch(""),
});

const RuntimeMoveSchema = z.object({
  from_runtime_id: z.string().nullable().catch(null),
  to_runtime_id: z.string(),
  /** Open set: treat an unknown value as a move without a stated reason. */
  reason: z.string().catch(""),
  /** False for a move that was only recorded. */
  applied: z.boolean().catch(false),
  created_at: z.string().catch(""),
});

export const RuntimeOrderSchema = z.object({
  enabled: z.boolean().catch(false),
  held: z.boolean().catch(false),
  // Not `.catch([])`: a list that cannot be read must not look like "no list",
  // or saving would erase it.
  entries: z.array(RuntimeOrderEntrySchema),
  last_move: RuntimeMoveSchema.nullable().catch(null),
});

export type RuntimeOrder = z.infer<typeof RuntimeOrderSchema>;
/**
 * `keep_settings` is sent only. False means the settings were edited here;
 * otherwise the server keeps the ones it has, which may be newer than ours.
 */
export type RuntimeOrderEntry = RuntimeOrder["entries"][number] & { keep_settings?: boolean };
