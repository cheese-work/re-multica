// The Baseline screens. Writes one capture config per screen and width, and prints their paths.
// Usage: node screens.mjs <seed.json> <web base> <out dir> [screen ...]
import { readFileSync, writeFileSync } from "node:fs";

const [seedFile, base, out, ...only] = process.argv.slice(2);
const { token, slug, issue, agent } = JSON.parse(readFileSync(seedFile, "utf8"));
const ws = `/${slug}`;
// The workspace issue list keeps its display choice per surface; "board" is the default.
const view = (viewMode) => ({
  [`multica_issue_surface_views:${slug}`]: JSON.stringify({ state: { surfaces: { "workspace:all": { state: { viewMode }, updatedAt: new Date().toISOString() } } }, version: 1 }),
});
const draft = "text=Keep a draft order after a reload";

// name, path, ready selector, extra config, height at 1440, height at 390
const screens = [
  ["issue-detail", `${ws}/issues/${issue}`, "text=Timeout added in the next push", {}, 2400, 3400],
  ["issues-list", `${ws}/issues`, draft, { storage: view("list") }],
  ["board", `${ws}/issues`, draft],
  ["inbox", `${ws}/inbox`, "text=Add a dry run to the warehouse import"],
  ["my-issues", `${ws}/my-issues`, "text=Keep the search field focused after a reload"],
  ["agents", `${ws}/agents`, "text=Reviewer"],
  ["agent-detail", `${ws}/agents/${agent}`, "text=Builder"],
  ["runtimes", `${ws}/runtimes`, "text=Linux x86_64"],
  ["settings", `${ws}/settings`, "text=Git identity"],
  ["docs", `${ws}/docs`, "text=Hướng dẫn phát hành"],
  ["changelog", "/changelog", "h1", { token: undefined }],
  ["sign-in", "/login", "input", { token: undefined }],
];

for (const [name, path, ready, extra = {}, tall = 900, narrowTall = 844] of screens) {
  if (only.length && !only.includes(name)) continue;
  for (const [width, height] of [[1440, tall], [390, narrowTall]]) {
    const dir = `${out}/${name}-${width}`;
    writeFileSync(`${dir}.json`, JSON.stringify({ token, base, path, ready, width, height, out: dir, ...extra }));
    console.log(`${dir}.json`);
  }
}
