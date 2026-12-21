import { z } from "zod";

/** GET /api/runtimes/mirror: the server's pinned daemon build, or why there is none. */
export const DaemonMirrorSummarySchema = z.object({
  state: z.enum(["serving", "not_configured", "unavailable"]).catch("unavailable"),
  version: z.string().optional().catch(undefined),
  source: z.string().optional().catch(undefined),
  targets: z.array(z.string()).optional().catch(undefined),
});
export type DaemonMirrorSummary = z.infer<typeof DaemonMirrorSummarySchema>;

export type MirrorMachineStatus = "up_to_date" | "stale" | "ahead" | "unknown" | "offline";

// Same shape the daemon accepts: 0.17.0 or 0.17.0-YYYYMMDD-HHMM, no padded parts.
const VERSION = /^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(\d{8}-\d{4}))?$/;

function parseVersion(v: string | null): [number, number, number, string] | null {
  const m = v?.trim().match(VERSION);
  // Like Go's time.Parse("20060102-1504"), a stamp must name a minute that exists.
  const n = m?.[4]?.match(/\d\d/g)?.map(Number);
  const t = n && new Date(Date.UTC(n[0]! * 100 + n[1]!, n[2]! - 1, n[3], n[4], n[5]));
  if (!m || (t && t.toISOString().replace(/\D/g, "").slice(0, 12) !== m[4]!.replace("-", ""))) return null;
  return [Number(m[1]), Number(m[2]), Number(m[3]), m[4] ?? ""];
}

/**
 * Compares a machine's installed daemon with the server pin. Anything that
 * cannot be read on either side is "unknown", never "up_to_date". A stamped
 * pin outranks the plain release with the same base, as the daemon decides.
 */
export function mirrorMachineStatus(
  installed: string | null,
  pin: string,
  online: boolean,
): MirrorMachineStatus {
  if (!online) return "offline";
  const have = parseVersion(installed);
  const want = parseVersion(pin);
  if (!have || !want || !want[3]) return "unknown";
  const order = [have[0] - want[0], have[1] - want[1], have[2] - want[2], have[3] < want[3] ? -1 : have[3] > want[3] ? 1 : 0];
  const first = order.find((d) => d !== 0) ?? 0;
  return first < 0 ? "stale" : first > 0 ? "ahead" : "up_to_date";
}
