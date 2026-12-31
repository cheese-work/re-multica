import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { judge, load, measure, postgresHostsOverride, startupTimeline, summarize, tracked } from "./cd-rehearse.mjs";

const at = (start, ok = true, ms = 5) => ({ at: start, ms, ok });

test("tracked finds the processes the runner would kill, and never the caller", () => {
  const proc = mkdtempSync(join(tmpdir(), "cd-rehearse-proc-"));
  const add = (pid, environ) => (mkdirSync(join(proc, pid)), environ === undefined || writeFileSync(join(proc, pid, "environ"), environ.join("\0") + "\0"));
  add("10", ["PATH=/bin", "RUNNER_TRACKING_ID=job"]);
  add("11", ["PATH=/bin", "RUNNER_TRACKING_ID=job-2"]);
  add("12", ["NOTE=RUNNER_TRACKING_ID=job"]);
  add("13", ["RUNNER_TRACKING_ID=job"]);
  add("14");
  add("self", ["RUNNER_TRACKING_ID=job"]);
  assert.deepEqual(tracked("job", proc, 13), [10]);
});

test("summarize measures the longest outage between two requests that worked", () => {
  assert.deepEqual(summarize([at(0), at(50), at(100, false), at(150, false), at(200, true, 40), at(250, false), at(300)]), { requests: 7, failed: 3, gapMs: 150, slowestMs: 40, pauseMs: 50 });
  assert.equal(summarize([at(0), at(50)]).gapMs, 0);
  assert.equal(summarize([at(0), at(50), at(4000)]).pauseMs, 3950, "a load that stopped sending proves nothing about that time");
  assert.equal(summarize([at(200), at(0), at(100, false)]).gapMs, 200, "answers arrive out of order");
  assert.equal(summarize([at(0), at(50, false), at(100, false)]).gapMs, 100, "an outage that never ended still counts");
});

test("load counts refusals as answers, and server or connection errors as failures", async () => {
  const replies = { ok: 200, refused: 404, broken: 502 };
  const stop = load(["ok", "refused", "broken", "dead"].map((n) => [n, n]), async (url) => {
    if (url === "dead") throw new TypeError("fetch failed");
    return new Response("", { status: replies[url] });
  });
  await new Promise((r) => setTimeout(r, 180));
  const m = await stop();
  assert.ok(m.ok.requests > 0);
  assert.deepEqual([m.ok.failed, m.refused.failed], [0, 0]);
  assert.deepEqual([m.broken.failed, m.dead.failed], [m.broken.requests, m.dead.requests]);
});

test("a cutover passes only when the direct API failed, the proxy lost nothing and the load never paused", () => {
  const m = (failed, over = {}) => ({ requests: 100, failed, pauseMs: 60, ...over });
  assert.deepEqual(judge({ "API GET": m(9), "Web page": m(0), "Proxy: API GET": m(0) }), []);
  assert.match(judge({ "API GET": m(9), "Proxy: API GET": m(1) }).join(), /^Proxy: API GET: 1 of 100 requests failed$/);
  assert.match(judge({ "API GET": m(0) }).join(), /^control: API GET shows no gap/);
  assert.match(judge({ "Web page": m(0, { pauseMs: 4000 }) }).join(), /paused for 4000 ms/);
  assert.match(judge({ "Proxy: API GET": m(0, { requests: 0 }) }).join(), /0 of 0/);
});

test("startup diagnostics retain pre-HTTP milestones and omit log payloads", () => {
  const report = startupTimeline([
    "2026-12-29T08:31:24.000Z Running database migrations...",
    "2026-12-29T08:31:29.000Z 08:31:29.000 WRN database unavailable before migrations; retrying error=lookup postgres: i/o timeout",
    "2026-12-29T08:32:10.000Z Starting server...",
    "2026-12-29T08:32:15.000Z 08:32:15.000 WRN database unavailable during server startup; retrying error=connection refused",
    "2026-12-29T08:32:16.000Z 08:32:16.000 INF connected to database dsn=secret",
    "2026-12-29T08:32:16.100Z 08:32:16.100 INF server starting port=8080",
    "2026-12-29T08:32:16.200Z 08:32:16.200 INF http request path=/secret",
    "2026-12-29T08:32:16.300Z 08:32:16.300 INF http request path=/database unavailable during server startup; retrying",
  ].join("\n"));
  assert.deepEqual(report, [
    "2026-12-29T08:31:24.000Z migration started",
    "2026-12-29T08:31:29.000Z migration database retry (lookup)",
    "2026-12-29T08:32:10.000Z server process started",
    "2026-12-29T08:32:15.000Z server database retry (connection refused)",
    "2026-12-29T08:32:16.000Z database connected",
    "2026-12-29T08:32:16.100Z HTTP server starting",
  ]);
});

test("the load keeps sending while the cutover blocks this process, and counts refused connections", async () => {
  const stop = measure([["closed port", "http://127.0.0.1:1/"]]);
  await new Promise((r) => setTimeout(r, 1000));
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 2000); // like spawnSync
  const m = (await stop())["closed port"];
  assert.ok(m.requests > 25 && m.pauseMs < 1500, JSON.stringify(m));
  assert.equal(m.failed, m.requests);
});

test("the rehearsal runs only for CD changes, on a hosted runner, with read-only rights", () => {
  const wf = readFileSync(new URL("../.github/workflows/cd-rehearsal.yml", import.meta.url), "utf8");
  assert.match(wf, /^on:\n {2}pull_request:\n {4}paths:\n/m);
  assert.doesNotMatch(wf, /schedule:|push:|self-hosted|pull_request_target|: write/);
  assert.match(wf, /runs-on: ubuntu-24\.04/);
  for (const path of ["scripts/cd-deploy.mjs", "scripts/cd-rehearse.mjs", ".github/workflows/cd-rehearsal.yml"]) assert.ok(wf.includes(`- ${path}\n`), path);
});

test("the hold proxy listens on loopback only, takes no live port and needs no DNS", () => {
  const read = (f) => readFileSync(new URL(`../${f}`, import.meta.url), "utf8");
  const compose = read("deploy/cd/proxy/docker-compose.yml");
  assert.match(compose, /image: \S+@sha256:[0-9a-f]{64}$/m);
  assert.match(compose, /network_mode: host$/m);
  const caddy = read("deploy/cd/proxy/Caddyfile");
  const sites = [...caddy.matchAll(/^http:\/\/:(\S+) \{\n\tbind 127\.0\.0\.1\n\timport held (\S+)$/gm)].map((m) => [m[1], m[2]]);
  assert.deepEqual(sites, [["{$PROXY_API_PORT:18180}", "{$BACKEND_PORT:8080}"], ["{$PROXY_WEB_PORT:13100}", "{$FRONTEND_PORT:3000}"]]);
  assert.equal(caddy.match(/^http:/gm).length, 2);
  assert.match(caddy, /reverse_proxy \{file\.\/state\/upstream\}:\{args\[0\]\} /);
});

test("the rehearsal binds the postgres hostname to the discovered IPv4 address", () => {
  assert.equal(postgresHostsOverride("10.89.0.2"), 'services:\n  backend:\n    extra_hosts:\n      - "postgres:10.89.0.2"\n');
  assert.throws(() => postgresHostsOverride(""), /no rehearsal IPv4 address/);
  assert.throws(() => postgresHostsOverride("127.0.0.1\nexample"), /no rehearsal IPv4 address/);
});
