import { z } from "zod";

const url = z.string().url().refine((value) => {
  try {
    const parsed = new URL(value);
    return parsed.protocol === "https:" && !parsed.username && !parsed.password;
  } catch { return false; }
});
export const ServerPackageSchema = z.object({
  installer_url: url,
  installer_sha256: z.string().regex(/^[a-fA-F0-9]{64}$/),
  package_url: url,
  package_sha256: z.string().regex(/^[a-fA-F0-9]{64}$/),
  server_url: url,
  app_url: url,
  gateway_url: url,
});
const quote = (value: string) => "'" + value.replaceAll("'", "'\\''") + "'";

export function serverPackageCommand(data: unknown, workspaceId: string): string | null {
  const parsed = ServerPackageSchema.safeParse(data);
  if (!parsed.success || !workspaceId) return null;
  const p = parsed.data;
  return [
    "d=$(mktemp -d) && (",
    'trap \'rm -rf "$d"\' EXIT',
    'cd "$d" &&',
    `curl -fsSL ${quote(p.installer_url)} -o install.sh &&`,
    `printf '%s  install.sh\\n' ${quote(p.installer_sha256)} | sha256sum -c - &&`,
    `sudo bash install.sh --package ${quote(p.package_url)} --sha256 ${quote(p.package_sha256)} \\`,
    `  --server-url ${quote(p.server_url)} --app-url ${quote(p.app_url)} \\`,
    `  --gateway-url ${quote(p.gateway_url)} --workspace ${quote(workspaceId)}`,
    ")",
  ].join("\n");
}

export const ServerPackageResponseSchema = z.object({ server_package: ServerPackageSchema.nullable() });
