import { z } from "zod";

const ToolUseItemSchema = z.object({
  /** Empty for a server from outside the workspace library. */
  id: z.string().catch(""),
  name: z.string(),
  runs: z.number(),
});

// The lists are required: one that cannot be read must not look like "no use".
export const AgentToolUseSchema = z.object({
  /** How many finished runs the counts look back on. */
  runs: z.number(),
  skills: z.array(ToolUseItemSchema),
  servers: z.array(ToolUseItemSchema),
});

export type AgentToolUse = z.infer<typeof AgentToolUseSchema>;
