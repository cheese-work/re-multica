// Puts a captured frame on the Doop canvas and measures Doop's own rendering against the app.
// Usage: node scripts/baseline/publish.mjs <out dir of run.sh> <commit>
// Every screen that passed gets a frame named for the commit; a second run updates those frames.
// Doop's export is compared too, as information: its renderer draws text differently.
// Reads the Doop token from ~/.claude.json at run time. It is never printed or written anywhere.
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { compare } from "./compare.mjs";
import { baselineDestination } from "./destination.mjs";

const agent_name = "Baseline publisher";
const { canvas, page, canvasURL, server } = baselineDestination();
const { chromium } = await import("@playwright/test");

let session;
let id = 0;
async function rpc(method, params, notify) {
  const res = await fetch(server.url, {
    method: "POST",
    redirect: "error", // keep credentials on the configured MCP origin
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
async function tool(name, args, tries = 5) {
  const result = await rpc("tools/call", { name, arguments: { ...args, agent_name } });
  const text = result.content.filter((c) => c.type === "text").map((c) => c.text).join("\n");
  if (result.isError) {
    if (tries > 1 && /429|rate|too many/i.test(text)) {
      await new Promise((done) => setTimeout(done, 65000));
      return tool(name, args, tries - 1);
    }
    throw new Error(`${name}: ${text.slice(0, 1000)}`);
  }
  return text;
}
const firstUrl = (text) => text.match(/https:\/\/[^\s"'\\)]+/)?.[0];

const [root, commit] = process.argv.slice(2);
const sha = commit.slice(0, 9);
const read = (file) => JSON.parse(readFileSync(file, "utf8"));
const json = (text) => JSON.parse(text.slice(text.indexOf("{"), text.lastIndexOf("}") + 1));
await rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "baseline-publish", version: "1" } });
await rpc("notifications/initialized", {}, true);

// Doop refuses data: URIs. Fonts are not uploaded: the canvas font library is shared by every
// frame, and Doop supplies Inter and Geist Mono by name. Pictures become assets.
const uploaded = new Map();
async function withoutDataUris(file) {
  let html = readFileSync(file, "utf8").replace(/@font-face\s*\{[^}]*data:[^}]*\}/g, "");
  for (const [uri, base64] of html.matchAll(/data:image\/[a-z+]+;base64,([A-Za-z0-9+/=]+)/g)) {
    if (!uploaded.has(uri)) {
      const url = firstUrl(await tool("upload_asset", { canvas_id: canvas, data: base64 }));
      if (!url) throw new Error("asset upload gave no URL");
      uploaded.set(uri, url);
    }
    html = html.replaceAll(uri, uploaded.get(uri));
  }
  if (/\bdoop\.design\//i.test(html)) {
    throw new Error("Baseline frame HTML still references doop.design");
  }
  return html;
}

const onPage = json(await tool("get_canvas", { canvas_id: canvas, page_id: page, view: "layout" })).frames;
const mine = onPage.filter((f) => f.pageId === page && f.name.endsWith(`CAPTURE ${sha}`));
// A new commit gets a new pair of columns to the right; nothing on the page is replaced.
const left = mine.length ? Math.min(...mine.map((f) => f.x)) : Math.max(0, ...onPage.filter((f) => f.pageId === page).map((f) => f.x + f.width)) + 160;

// Only for the Doop score, which is information: publishing goes on without it.
const browser = await chromium.launch({ executablePath: process.env.BASELINE_CHROMIUM || undefined }).catch(() => null);
let y = 0;
const rows = [];
for (const [screen, title] of Object.entries(read(new URL("./titles.json", import.meta.url)))) {
  let tallest = 0;
  for (const width of [1440, 390]) {
    const dir = `${root}/${screen}-${width}`;
    if (!existsSync(`${dir}/report.json`)) {
      rows.push({ screen, width, published: false, reason: "not captured" });
      continue;
    }
    const s = read(`${dir}/report.json`);
    tallest = Math.max(tallest, s.height);
    if (s.equalPercent < 99.99) {
      rows.push({ screen, width, equalPercent: s.equalPercent, published: false });
      continue;
    }
    const name = `Baseline · ${title} · ${width} · CAPTURE ${sha}`;
    const html = await withoutDataUris(`${dir}/frame.html`);
    let frameId = mine.find((f) => f.name === name)?.id;
    if (!frameId) {
      const made = json(await tool("create_frame", { canvas_id: canvas, pageId: page, name, html, x: left + (width === 1440 ? 0 : 1520), y, width, height: s.height }));
      frameId = made.id ?? made.frameId ?? made.frame?.id;
      if (!frameId) throw new Error(`create_frame gave no id for ${name}`);
    } else {
      await tool("set_frame_html", { frame_id: frameId, html });
    }
    const row = { screen, width, equalPercent: s.equalPercent, published: true, frame: `${canvasURL.origin}${canvasURL.pathname}?frame=${encodeURIComponent(frameId)}` };
    try {
      if (!browser) throw new Error("no local browser to compare with");
      const png = await fetch(firstUrl(await tool("export_frame", { frame_id: frameId, format: "png", scale: 2 }))); // public URL: no token
      if (!png.ok) throw new Error(`export download: ${png.status}`);
      writeFileSync(`${dir}/doop.png`, Buffer.from(await png.arrayBuffer()));
      row.doopPercent = (await compare(browser, `${dir}/app.png`, `${dir}/doop.png`, `${dir}/doop-diff.png`)).equalPercent;
    } catch (error) {
      row.doopError = error.message.slice(0, 200);
    }
    rows.push(row);
    console.log(JSON.stringify(row));
  }
  y += tallest ? tallest + 80 : 0;
}
await browser?.close();
// The page must really hold what was reported as published before anyone records it.
const now = json(await tool("get_canvas", { canvas_id: canvas, page_id: page, view: "layout" })).frames;
for (const row of rows.filter((r) => r.published)) {
  if (!now.some((f) => f.pageId === page && row.frame.endsWith(`=${encodeURIComponent(f.id)}`) && f.name.endsWith(`CAPTURE ${sha}`))) row.published = false;
}
writeFileSync(`${root}/published.json`, JSON.stringify(rows, null, 2));
if (rows.some((r) => !r.published)) process.exitCode = 1;
