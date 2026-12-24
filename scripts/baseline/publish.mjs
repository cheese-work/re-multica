// Puts a captured frame on the Doop canvas and measures Doop's own rendering against the app.
// Usage: node scripts/baseline/publish.mjs <capture-dir> <frame name> <width> <height> <x> <y> [frame id]
// Reads the Doop token from ~/.claude.json at run time. It is never printed or written anywhere.
import { chromium } from "@playwright/test";
import { readFileSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { compare } from "./compare.mjs";

const CANVAS = "JQmO0HcJLF";
const PAGE = "fFLeS-Ito5"; // Baseline
const agent_name = "Claude-RC454";

const server = JSON.parse(readFileSync(`${homedir()}/.claude.json`, "utf8")).mcpServers.doop;
if (new URL(server.url).origin !== "https://doop.design") throw new Error("the doop server is not https://doop.design");

let session;
let id = 0;
async function rpc(method, params, notify) {
  const res = await fetch(server.url, {
    method: "POST",
    redirect: "error", // the token goes to doop.design only
    headers: {
      ...server.headers,
      "Content-Type": "application/json",
      Accept: "application/json, text/event-stream",
      ...(session && { "Mcp-Session-Id": session }),
    },
    body: JSON.stringify({ jsonrpc: "2.0", method, params, ...(!notify && { id: ++id }) }),
  });
  session ||= res.headers.get("mcp-session-id");
  const text = await res.text();
  if (!res.ok) throw new Error(`${method}: ${res.status} ${text.slice(0, 500)}`);
  if (notify) return;
  const messages = text.startsWith("{") ? [text] : text.split("\n").filter((l) => l.startsWith("data:")).map((l) => l.slice(5));
  const reply = messages.map((m) => JSON.parse(m)).find((m) => m.id === id);
  if (reply.error) throw new Error(`${method}: ${JSON.stringify(reply.error).slice(0, 500)}`);
  return reply.result;
}
async function tool(name, args) {
  const result = await rpc("tools/call", { name, arguments: { ...args, agent_name } });
  const text = result.content.filter((c) => c.type === "text").map((c) => c.text).join("\n");
  if (result.isError) throw new Error(`${name}: ${text.slice(0, 1000)}`);
  return text;
}
const firstUrl = (text) => text.match(/https:\/\/[^\s"'\\)]+/)?.[0];

const [dir, name, width, height, x, y, frameArg] = process.argv.slice(2);
await rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "baseline-publish", version: "1" } });
await rpc("notifications/initialized", {}, true);

// Doop refuses data: URIs. Fonts are not uploaded: the canvas font library is shared by every
// frame, and Doop supplies Inter and Geist Mono by name.
let n = 0;
let html = readFileSync(`${dir}/frame.html`, "utf8")
  .replace(/@font-face\s*\{[^}]*data:[^}]*\}/g, "");
for (const [uri, base64] of new Map([...html.matchAll(/data:image\/[a-z+]+;base64,([A-Za-z0-9+/=]+)/g)].map((m) => [m[0], m[1]]))) {
  const url = firstUrl(await tool("upload_asset", { canvas_id: CANVAS, data: base64 }));
  if (!url) throw new Error("asset upload gave no URL");
  html = html.replaceAll(uri, url);
  n++;
}

const size = { width: +width, height: +height };
let frameId = frameArg;
if (!frameId) {
  const reply = await tool("create_frame", { canvas_id: CANVAS, pageId: PAGE, name, html: "<p></p>", x: +x, y: +y, ...size });
  const r = JSON.parse(reply.slice(reply.indexOf("{"), reply.lastIndexOf("}") + 1));
  frameId = r.id ?? r.frameId ?? r.frame_id ?? r.frame?.id;
  if (!frameId) throw new Error(`create_frame gave no id: ${reply.slice(0, 500)}`);
  console.log("created frame", frameId);
}
await tool("set_frame_html", { frame_id: frameId, html });

const exported = await tool("export_frame", { frame_id: frameId, format: "png", scale: 2 });
const png = await fetch(firstUrl(exported)); // public URL: no token
if (!png.ok) throw new Error(`export download: ${png.status}`);
writeFileSync(`${dir}/doop.png`, Buffer.from(await png.arrayBuffer()));

const browser = await chromium.launch({ executablePath: process.env.BASELINE_CHROMIUM || undefined });
const result = await compare(browser, `${dir}/app.png`, `${dir}/doop.png`, `${dir}/doop-diff.png`);
await browser.close();
const report = { frame: `https://doop.design/c/${CANVAS}?frame=${frameId}`, bytes: html.length, uploads: n, ...result };
writeFileSync(`${dir}/doop-report.json`, JSON.stringify(report, null, 2));
console.log(JSON.stringify(report, null, 2));
if (result.equalPercent < 99.99) process.exitCode = 1;
