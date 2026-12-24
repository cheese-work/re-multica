#!/usr/bin/env node
// Rehearses cd-deploy.mjs on a throwaway Linux runner with rootless podman and two real releases.
// It first reproduces the runner cleanup that killed a finished deployment, then measures how long
// requests fail during a cutover. Run by .github/workflows/cd-rehearsal.yml. Never run it on a host
// that serves anyone: it kills processes and recreates containers.
import { execFileSync, spawn } from "node:child_process";
import { appendFileSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, renameSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { cutover } from "./cd-deploy.mjs";

const PINS = { podman: "4.9.3", "podman-compose": "1.6.0" };
const image = (kind, digest) => `ghcr.io/cheese-work/re-multica-${kind}@sha256:${digest}`;
// Two consecutive releases, by the digests their cd-qualification records name. Only recorded
// digests are certain to be in the registry. No migration lies between these two, so the backup and the
// blocked rollback are not rehearsed.
const FROM = {
  sha: "09f3c301a03db2a3e27fa9082313490354f7e867",
  backend: image("backend", "66c58a7a9ea16aa96402e2a5e94fc2878d96e25dd8b26a6388cd6bded05777a5"),
  web: image("web", "fc2bbb7301e6a9527678979c76cbfeb71b12f2be8cbd9f112efe3751c5905ac9"),
};
const TO = {
  sha: "ca0a73a3b3dbf5ac397b996018a68d87d0cb2057",
  backend: image("backend", "15be4d7422fb42d09294754594a860b2ec343ac3921f0b2f9d91a686e041cc7e"),
  web: image("web", "105ecbd694aad89a69ee5c6c8bca8104fa7d25b19930ae9e58f0a98aa16d9a07"),
};
const API = "http://127.0.0.1:18080";
const WEB = "http://127.0.0.1:13000";
const PROXY_API = "http://127.0.0.1:18180";
const PROXY_WEB = "http://127.0.0.1:13100";
const CONTAINERS = ["rehearsal_backend_1", "rehearsal_frontend_1"];
const TRACKING_ID = "cd-rehearsal";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const assert = (ok, message) => { if (!ok) throw new Error(message); };

// The processes actions/runner would kill at the end of a job: every one, except the caller, whose
// environment at exec holds the job's tracking id (JobExtension.cs, LinuxProcessExtensions).
export function tracked(id, proc = "/proc", self = process.pid) {
  return readdirSync(proc).filter((pid) => /^\d+$/.test(pid) && Number(pid) !== self).filter((pid) => {
    try {
      return readFileSync(join(proc, pid, "environ"), "utf8").split("\0").includes(`RUNNER_TRACKING_ID=${id}`);
    } catch {
      return false; // ended, or another user's
    }
  }).map(Number);
}

// results: [{ at, ms, ok }] of one target. The gap runs from the last request that worked before a
// failure to the next one that worked, by start time. The pause is the longest time without a request.
export function summarize(results) {
  const sorted = [...results].sort((a, b) => a.at - b.at);
  let gap = 0;
  let good = sorted[0]?.at ?? 0;
  let failing = false;
  const pause = Math.max(0, ...sorted.slice(1).map((r, i) => r.at - sorted[i].at));
  for (const r of sorted) {
    if (r.ok && failing) gap = Math.max(gap, r.at - good);
    if (r.ok) good = r.at;
    failing = !r.ok;
  }
  if (failing) gap = Math.max(gap, sorted.at(-1).at - good);
  return { requests: sorted.length, failed: sorted.filter((r) => !r.ok).length, gapMs: gap, slowestMs: Math.max(0, ...sorted.filter((r) => r.ok).map((r) => r.ms)), pauseMs: pause };
}

// Sends each target a request every 50 ms, without waiting for answers, until stopped. Any answer
// below 500 counts: the POST target does not exist, and its refusal proves the backend replied.
export function load(targets, fetchImpl = fetch) {
  const pending = [];
  const results = Object.fromEntries(targets.map(([name]) => [name, []]));
  const timer = setInterval(() => {
    for (const [name, url, method = "GET"] of targets) {
      const at = Date.now();
      const done = (ok) => results[name].push({ at, ms: Date.now() - at, ok });
      pending.push(fetchImpl(url, { method, redirect: "manual", signal: AbortSignal.timeout(30_000) }).then(async (r) => (await r.arrayBuffer(), done(r.status < 500))).catch(() => done(false)));
    }
  }, 50);
  return async () => {
    clearInterval(timer);
    await Promise.all(pending);
    return Object.fromEntries(Object.entries(results).map(([name, r]) => [name, summarize(r)]));
  };
}

// Runs load() in a process of its own: cutover() blocks this one while a host command runs, which is
// exactly when requests fail. Returns the function that stops it and reads the summary.
export function measure(targets) {
  const { RUNNER_TRACKING_ID: _, ...env } = process.env;
  const child = spawn(process.execPath, [fileURLToPath(import.meta.url), "load", JSON.stringify(targets)], { env, stdio: ["pipe", "pipe", "inherit"] });
  let out = "";
  child.stdout.on("data", (d) => { out += d; });
  const closed = new Promise((r) => child.on("close", r));
  return async () => (child.stdin.end(), await closed, JSON.parse(out));
}

const answers = async (url) => (await fetch(url, { signal: AbortSignal.timeout(5000) }).catch(() => null))?.ok ?? false;
const serving = async () => (await answers(`${API}/readyz`)) && (await answers(`${WEB}/api/config`));
async function until(what, check, seconds = 180) {
  for (const end = Date.now() + seconds * 1000; Date.now() < end; await sleep(1000)) if (await check()) return;
  throw new Error(`timed out waiting for ${what}`);
}

async function main() {
  const { RUNNER_TRACKING_ID: _, ...env } = process.env;
  const sh = (cmd, args, e = env) => execFileSync(cmd, args, { encoding: "utf8", env: e, stdio: ["ignore", "pipe", "inherit"], timeout: 600_000 }).trim();
  for (const [tool, want] of Object.entries(PINS)) {
    const got = sh(tool, ["--version"]);
    assert(got.split(/\s+/).includes(want), `${tool} is not ${want}, the version this rehearsal stands for: ${got}`);
  }
  const root = fileURLToPath(new URL("..", import.meta.url));
  const dir = mkdtempSync(join(process.env.RUNNER_TEMP ?? tmpdir(), "cd-rehearsal-"));
  const file = (name, text, mode = 0o600) => (writeFileSync(join(dir, name), text, { mode }), join(dir, name));
  const envFile = file("stack.env", "JWT_SECRET=rehearsal-only-0123456789abcdef0123456789\nBACKEND_PORT=18080\nFRONTEND_PORT=13000\n");
  const compose = file("compose", `#!/bin/sh\ncd '${root}' && exec podman-compose --env-file '${envFile}' -p rehearsal -f docker-compose.selfhost.yml "$@"\n`, 0o700);
  const config = file("host.env", `COMPOSE=${compose}\nBACKUP=true\nHEALTH_URL=${API}/health\nREADY_URL=${API}/readyz\nSTATE_DIR=${dir}/state\nBACKEND_CONTAINER=${CONTAINERS[0]}\nWEB_CONTAINER=${CONTAINERS[1]}\nOBSERVE_SECONDS=10\n`);
  mkdirSync(join(dir, "state"));
  const images = file("from.yml", `services:\n  backend:\n    image: ${FROM.backend}\n  frontend:\n    image: ${FROM.web}\n`);
  const deploy = (o) => cutover({ config, run: "rehearsal", attempt: "1", runner: "rehearsal", ...o });
  const endJob = async () => {
    const pids = tracked(TRACKING_ID);
    for (const pid of pids) try { process.kill(pid, "SIGKILL"); } catch { /* its parent's death ended it */ }
    await sleep(2000);
    return pids.length;
  };

  // podman-compose hangs instead of failing when an image is missing, so pull every one first.
  for (const ref of [FROM.backend, FROM.web, TO.backend, TO.web]) sh("podman", ["pull", "-q", ref]);

  // The database predates the job, as it does on a real host.
  sh(compose, ["up", "-d", "postgres"]);
  await until("Postgres", () => { try { sh("podman", ["healthcheck", "run", "rehearsal_postgres_1"]); return true; } catch { return false; } }, 60);

  console.log("== outage: containers started the old way die with the job");
  sh(compose, ["-f", images, "up", "-d", "--no-build", "backend", "frontend"], { ...env, RUNNER_TRACKING_ID: TRACKING_ID });
  await until("the first release", serving);
  process.env.RUNNER_TRACKING_ID = TRACKING_ID; // from here cd-deploy.mjs runs inside the "job"
  assert((await deploy({ ...FROM, adopt: true })) === "current", "the first release was not adopted");
  assert((await endJob()) > 0, "no process carried the tracking id, so the outage is not reproduced");
  for (const c of CONTAINERS) assert(sh("podman", ["inspect", c, "--format", "{{.State.Status}}"]) === "running", `${c} is not listed as running`);
  assert(!(await answers(`${API}/health`)) && !(await answers(`${WEB}/login`)), "a port still answers, so the outage is not reproduced");

  console.log("== verify recreates them once, and they survive the next cleanup");
  const refused = await deploy({ sha: FROM.sha, verify: true }).then(() => "", (err) => err.message);
  assert(/serves again/.test(refused), `verify did not repair the outage: ${refused || "it passed"}`);
  await endJob();
  assert((await deploy({ sha: FROM.sha, verify: true })) === "verified", "the repaired containers died with the job");

  console.log("== the proxy holds a request until it is released");
  const state = join(dir, "proxy");
  mkdirSync(state);
  const send = (name, to) => (writeFileSync(join(state, `${name}.tmp`), `${to}\n`), renameSync(join(state, `${name}.tmp`), join(state, name)));
  send("api", "backend");
  send("web", "frontend");
  sh("podman-compose", ["-f", join(root, "deploy/cd/proxy/docker-compose.yml"), "up", "-d"], { ...env, PROXY_STATE_DIR: state, PROXY_NETWORK: "rehearsal_default" });
  await until("the proxy", async () => (await answers(`${PROXY_API}/readyz`)) && (await answers(`${PROXY_WEB}/api/config`)), 30);
  send("api", "127.0.0.1");
  const asked = Date.now();
  const held = fetch(`${PROXY_API}/api/cd-rehearsal`, { method: "POST", body: "held" }).then((r) => ({ status: r.status, ms: Date.now() - asked }));
  await sleep(3000);
  send("api", "backend");
  const answer = await held;
  assert(answer.status < 500 && answer.ms >= 3000, `the proxy did not hold the request: ${JSON.stringify(answer)}`);

  // Both paths, same cutover. Nothing holds the proxy here, so it can still lose a request that
  // arrives while a container shuts down.
  console.log("== cutover under load");
  const ids = () => CONTAINERS.map((c) => sh("podman", ["inspect", c, "--format", "{{.Id}}"]));
  const before = ids();
  const stop = measure([
    ["API GET", `${API}/readyz`], ["API POST", `${API}/api/cd-rehearsal`, "POST"], ["Web page", `${WEB}/login`], ["Web to API", `${WEB}/api/config`],
    ["Proxy: API GET", `${PROXY_API}/readyz`], ["Proxy: API POST", `${PROXY_API}/api/cd-rehearsal`, "POST"], ["Proxy: web page", `${PROXY_WEB}/login`]]);
  await sleep(3000);
  const outcome = await deploy(TO).catch((err) => err.message);
  const measured = await stop();
  assert(outcome === "deployed", `cutover ended as ${outcome}`);
  const after = ids();
  assert(before.every((id, i) => id !== after[i]), "a container was not replaced, so there was no cutover to measure");
  await endJob();
  assert((await deploy({ sha: TO.sha, verify: true })) === "verified", "the deployed containers died with the job");

  const rows = Object.entries(measured).map(([name, m]) => `| ${name} | ${m.requests} | ${m.failed} | ${(m.gapMs / 1000).toFixed(1)} s | ${(m.slowestMs / 1000).toFixed(1)} s |`);
  const table = ["| Target | Requests | Failed | Longest gap | Slowest answer |", "|---|---|---|---|---|", ...rows].join("\n");
  console.log(table);
  // One backend stops before the next starts, so requests to its own port must fail.
  for (const [name, m] of Object.entries(measured)) assert(m.pauseMs < 1000, `${name}: the load paused for ${m.pauseMs} ms, so the numbers are not complete`);
  for (const name of ["API GET", "API POST"]) assert(measured[name].failed > 0, `control: ${name} shows no gap, so the load did not see the cutover`);
  for (const [name, m] of Object.entries(measured).filter(([n]) => n.startsWith("Proxy"))) assert(m.failed < measured["API GET"].failed, `${name}: the proxy lost ${m.failed} requests, no fewer than the direct port`);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `### Cutover rehearsal\n\n${table}\n`);
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  if (process.argv[2] === "load") {
    const stop = load(JSON.parse(process.argv[3]));
    process.stdin.resume().on("end", async () => console.log(JSON.stringify(await stop())));
  } else await main();
}
