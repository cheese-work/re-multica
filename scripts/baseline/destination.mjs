import { readFileSync } from "node:fs";
import { homedir } from "node:os";

function destinationURL(value, setting) {
  const url = URL.parse(value);
  if (!url || url.protocol !== "https:" || url.username || url.password) {
    throw new Error(`${setting} must be an HTTPS URL without embedded credentials`);
  }
  const host = url.hostname.replace(/\.$/, "");
  if (host === "doop.design" || host.endsWith(".doop.design")) {
    throw new Error(`${setting} points to the read-only Doop host`);
  }
  return url;
}

export function baselineDestination(
  env = process.env,
  readConfig = () => JSON.parse(readFileSync(`${homedir()}/.claude.json`, "utf8")),
) {
  const canvasURL = destinationURL(env.BASELINE_DOOP_CANVAS_URL, "BASELINE_DOOP_CANVAS_URL");
  const canvas = /^\/c\/([\w-]+)$/.exec(canvasURL.pathname)?.[1];
  const page = canvasURL.searchParams.get("page");
  if (!canvas || !page) throw new Error("BASELINE_DOOP_CANVAS_URL must include a canvas and page");
  const key = env.BASELINE_DOOP_MCP_SERVER;
  if (!key) throw new Error("Set BASELINE_DOOP_MCP_SERVER to the destination MCP entry");
  const config = readConfig().mcpServers;
  const server = config && Object.hasOwn(config, key) ? config[key] : undefined;
  if (!server?.url) throw new Error("The configured Doop MCP entry has no URL");
  destinationURL(server.url, "Doop MCP entry");
  return { canvasURL, canvas, page, server };
}
