#!/usr/bin/env node
// Rehearses cd-deploy.mjs on a throwaway Linux runner with rootless podman and two real releases.
// It first reproduces the runner cleanup that killed a finished deployment, then repeats a cutover
// under load: requests to the published ports fail for a while, requests through deploy/cd/proxy must not. Run by .github/workflows/cd-rehearsal.yml. Never run it on a host
// that serves anyone: it kills processes and recreates containers.
import { execFile, execFileSync, spawn } from "node:child_process";
import { appendFileSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, renameSync, writeFileSync } from "node:fs";
import { isIPv4 } from "node:net";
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
// One clean cutover proves little: an earlier design lost nothing in one run and most requests in another.
const ROUNDS = 10;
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

// Observe the replacement while it is starting, before its DNS recovers
// or the next round replaces it. Sample a passing round the same way.
function observeDNS(round, previousBackend, env) {
  const run = (cmd, args) => new Promise((resolve) => {
    execFile(cmd, args, { env, timeout: 3_000, maxBuffer: 16_384 }, (err, stdout, stderr) => {
      resolve({ code: err?.code ?? err?.signal ?? 0, output: (stdout + stderr).trim() });
    });
  });
  const inspect = (name) => run("podman", ["inspect", "--format",
    "{{.Id}}|{{.State.Status}}|{{json .NetworkSettings.Networks}}", name]);
  let sampling;
  const sample = async () => {
    const backend = await inspect(CONTAINERS[0]);
    const [id, state, networks] = backend.output.split("|");
    if (backend.code || id === previousBackend || state !== "running") return;

    const at = new Date().toISOString();
    const [postgres, daemon, resolver] = await Promise.all([
      inspect("rehearsal_postgres_1"),
      run("ps", ["-C", "aardvark-dns", "-o", "pid=,args="]),
      run("podman", ["exec", id, "/bin/sh", "-c",
        "cat /etc/resolv.conf && timeout 2 nslookup -type=A postgres"]),
    ]);
    const config = daemon.output.match(/(?:^|\s)--config[= ](\S+)/)?.[1];
    const registry = {};
    if (config) {
      for (const network of Object.keys(JSON.parse(networks))) {
        try {
          registry[network] = readFileSync(join(config, network), "utf8").trim();
        } catch (err) {
          registry[network] = err.code ?? "unavailable";
        }
      }
    }
    console.log(JSON.stringify({ round, at, backend: backend.output, postgres, daemon, registry, resolver }));
  };
  const tick = () => {
    sampling ??= sample().catch(err => {
      console.log(JSON.stringify({ round, dnsObservationError: err.message }));
    }).finally(() => { sampling = undefined; });
  };
  tick();
  const timer = setInterval(tick, 2_000);
  return async () => {
    clearInterval(timer);
    await sampling;
  };
}

// What is wrong with one measured cutover. One backend stops before the next starts, so requests to its
// own port must fail; through the proxy none may.
export function judge(measured) {
  const errors = [];
  for (const [name, m] of Object.entries(measured)) {
    if (m.pauseMs >= 1000) errors.push(`${name}: the load paused for ${m.pauseMs} ms, so the numbers are not complete`);
    if (name.startsWith("API") && !m.failed) errors.push(`control: ${name} shows no gap, so the load did not see the cutover`);
    if (name.startsWith("Proxy") && (m.failed || !m.requests)) errors.push(`${name}: ${m.failed} of ${m.requests} requests failed`);
  }
  return errors;
}

// Podman timestamps both entrypoint and server output. Retain only startup
// milestones and known failure classes, without raw messages or credentials.
export function startupTimeline(logs) {
  const milestones = [
    [/^Running database migrations\.\.\.$/, "migration started"],
    [/^Starting server\.\.\.$/, "server process started"],
    [/^\S+ WRN database unavailable (?:before migrations; retrying|during migration retry)\b/, "migration database retry"],
    [/^\S+ WRN database unavailable during server startup; retrying\b/, "server database retry"],
    [/^\S+ INF connected to database\b/, "database connected"],
    [/^\S+ INF server starting\b/, "HTTP server starting"],
  ];
  return logs.split("\n").flatMap((line) => {
    const space = line.indexOf(" ");
    const at = line.slice(0, space);
    if (!Number.isFinite(Date.parse(at))) return [];
    const message = line.slice(space + 1);
    const label = milestones.find(([pattern]) => pattern.test(message))?.[1];
    if (!label) return [];
    const reason = label.endsWith("retry")
      ? [/\blookup\b/, /connection refused/, /(?:deadline exceeded|i\/o timeout)/].find((pattern) => pattern.test(message))
      : null;
    const kind = reason && message.match(reason)[0];
    return [`${at} ${label}${kind ? ` (${kind})` : ""}`];
  });
}

export function postgresHostsOverride(address) {
  assert(isIPv4(address), "Postgres has no rehearsal IPv4 address");
  return `services:\n  backend:\n    extra_hosts:\n      - "postgres:${address}"\n`;
}

const answers = async (url) => (await fetch(url, { signal: AbortSignal.timeout(5000) }).catch(() => null))?.ok ?? false;
const serving = async () => (await answers(`${API}/readyz`)) && (await answers(`${WEB}/api/config`));
async function until(what, check, seconds = 180) {
  for (const end = Date.now() + seconds * 1000; Date.now() < end; await sleep(1000)) if (await check()) return;
  throw new Error(`timed out waiting for ${what}`);
}

async function main() {
  const { RUNNER_TRACKING_ID: _, ...env } = process.env;
  const sh = (cmd, args, e = env, options = {}) => execFileSync(cmd, args, {
    encoding: "utf8", env: e, stdio: ["ignore", "pipe", "inherit"], timeout: 600_000, ...options,
  }).trim();
  for (const [tool, want] of Object.entries(PINS)) {
    const got = sh(tool, ["--version"]);
    assert(got.split(/\s+/).includes(want), `${tool} is not ${want}, the version this rehearsal stands for: ${got}`);
  }
  const root = fileURLToPath(new URL("..", import.meta.url));
  const dir = mkdtempSync(join(process.env.RUNNER_TEMP ?? tmpdir(), "cd-rehearsal-"));
  const file = (name, text, mode = 0o600) => (writeFileSync(join(dir, name), text, { mode }), join(dir, name));
  const state = join(dir, "proxy");
  mkdirSync(state);
  const send = (to) => (writeFileSync(join(state, "upstream.tmp"), `${to}\n`), renameSync(join(state, "upstream.tmp"), join(state, "upstream")));
  send("127.0.0.1");
  const envFile = file("stack.env", "JWT_SECRET=rehearsal-only-0123456789abcdef0123456789\nBACKEND_PORT=18080\nFRONTEND_PORT=13000\n");
  const composeWrapper = (extra = "") => file("compose", `#!/bin/sh\ncd '${root}' && exec podman-compose --env-file '${envFile}' -p rehearsal -f docker-compose.selfhost.yml${extra} "$@"\n`, 0o700);
  const compose = composeWrapper();
  const config = file("host.env", `COMPOSE=${compose}\nBACKUP=true\nHEALTH_URL=${API}/health\nREADY_URL=${API}/readyz\nSTATE_DIR=${dir}/state\nBACKEND_CONTAINER=${CONTAINERS[0]}\nWEB_CONTAINER=${CONTAINERS[1]}\nOBSERVE_SECONDS=10\nPROXY_STATE_DIR=${state}\n`);
  mkdirSync(join(dir, "state"));
  const images = file("from.yml", `services:\n  backend:\n    image: ${FROM.backend}\n  frontend:\n    image: ${FROM.web}\n`);
  const deploy = (o) => cutover({ config, run: "rehearsal", attempt: "1", runner: "rehearsal", ...o });
  const ids = () => CONTAINERS.map((c) => sh("podman", ["inspect", c, "--format", "{{.Id}}"]));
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

  // Postgres stays up across this rehearsal. Bind its inspected address in the
  // backend so a transient resolver outage cannot stall the database connection.
  const postgresAddress = () => sh("podman", ["inspect", "rehearsal_postgres_1", "--format",
    '{{(index .NetworkSettings.Networks "rehearsal_default").IPAddress}}']);
  const databaseIP = postgresAddress();
  const hosts = file("postgres-host.yml", postgresHostsOverride(databaseIP));
  composeWrapper(` -f '${hosts}'`);
  const checkDatabaseHost = () => {
    assert(postgresAddress() === databaseIP, "Postgres changed address during the rehearsal");
    const entries = sh("podman", ["exec", CONTAINERS[0], "cat", "/etc/hosts"])
      .split("\n").map((line) => line.trim().split(/\s+/));
    assert(entries.some(([ip, ...names]) => ip === databaseIP && names.includes("postgres")),
      "the replacement backend lacks the rehearsal Postgres host entry");
  };
  console.log(`Rehearsal backend maps postgres to ${databaseIP}`);

  console.log("== outage: containers started the old way die with the job");
  sh(compose, ["-f", images, "up", "-d", "--no-build", "backend", "frontend"], { ...env, RUNNER_TRACKING_ID: TRACKING_ID });
  await until("the first release", serving);
  process.env.RUNNER_TRACKING_ID = TRACKING_ID; // from here cd-deploy.mjs runs inside the "job"
  const adoptState = await deploy({ ...FROM, adopt: true });
  assert(adoptState === "current", "the first release was not adopted");
  assert((await endJob()) > 0, "no process carried the tracking id, so the outage is not reproduced");
  for (const c of CONTAINERS) assert(sh("podman", ["inspect", c, "--format", "{{.State.Status}}"]) === "running", `${c} is not listed as running`);
  assert(!(await answers(`${API}/health`)) && !(await answers(`${WEB}/login`)), "a port still answers, so the outage is not reproduced");

  const verifyOutage = (deployState) => deploy({ sha: FROM.sha, verify: true, deployState }).then(() => "", (err) => err.message);
  console.log("== verify after adoption reports the outage and leaves the containers in place");
  const adoptedIds = ids();
  const currentError = await verifyOutage(adoptState);
  assert(/deploy job reported current.*not recreated/s.test(currentError), `verify did not refuse recovery after adoption: ${currentError || "it passed"}`);
  assert(ids().every((id, i) => id === adoptedIds[i]), "verify replaced a container after adoption");

  // Replay the same outage with the deploy job result a completed cutover would report.
  console.log("== verify after a cutover recreates them once, and they survive the next cleanup");
  const deployedError = await verifyOutage("deployed");
  assert(/serves again/.test(deployedError), `verify did not repair the outage: ${deployedError || "it passed"}`);
  await endJob();
  assert((await deploy({ sha: FROM.sha, verify: true, deployState: "deployed" })) === "verified", "the repaired containers died with the job");

  console.log("== the proxy holds a request until it is released");
  sh("podman-compose", ["-f", join(root, "deploy/cd/proxy/docker-compose.yml"), "up", "-d"], { ...env, PROXY_STATE_DIR: state, BACKEND_PORT: "18080", FRONTEND_PORT: "13000" });
  await until("the proxy", async () => (await answers(`${PROXY_API}/readyz`)) && (await answers(`${PROXY_WEB}/api/config`)), 30);
  send("127.0.0.2");
  const asked = Date.now();
  const held = fetch(`${PROXY_API}/api/cd-rehearsal`, { method: "POST", body: "held" }).then((r) => ({ status: r.status, ms: Date.now() - asked }));
  await sleep(3000);
  send("127.0.0.1");
  const answer = await held;
  assert(answer.status < 500 && answer.ms >= 3000, `the proxy did not hold the request: ${JSON.stringify(answer)}`);

  const rows = [];
  const errors = [];
  for (let round = 1; round <= ROUNDS; round++) {
    console.log(`== cutover ${round} of ${ROUNDS} under load`);
    if (round > 1) {
      sh(compose, ["-f", images, "up", "-d", "--no-build", "backend", "frontend"]);
      await until("the first release", serving);
      assert((await deploy({ ...FROM, adopt: true })) === "current", "the first release was not adopted again");
    }
    const before = ids();
    const loadStartedAt = new Date().toISOString();
    const stop = measure([
      ["API GET", `${API}/readyz`], ["API POST", `${API}/api/cd-rehearsal`, "POST"], ["Web page", `${WEB}/login`],
      ["Proxy: API GET", `${PROXY_API}/readyz`], ["Proxy: API POST", `${PROXY_API}/api/cd-rehearsal`, "POST"], ["Proxy: web page", `${PROXY_WEB}/login`], ["Proxy: web to API", `${PROXY_WEB}/api/config`]]);
    await sleep(3000);
    const stopDNS = observeDNS(round, before[0], env);
    const outcome = await deploy(TO).catch((err) => err.message);
    const [measured] = await Promise.all([stop(), stopDNS()]);
    console.log(JSON.stringify(measured));
    const failures = judge(measured);
    // Capture the failed round before the next compose up replaces this
    // container. Its last 60 lines usually consist only of load requests.
    if (outcome !== "deployed" || failures.length) {
      try {
        const [backendStartedAt, backendRevision] = sh("podman", ["inspect", CONTAINERS[0], "--format",
          '{{.State.StartedAt}}|{{index .Config.Labels "org.opencontainers.image.revision"}}',
        ]).split("|");
        const logs = sh("sh", ["-c", 'exec podman logs --timestamps "$1" 2>&1', "sh", CONTAINERS[0]],
          env, { maxBuffer: 64 * 1024 * 1024 });
        // After an unsuccessful attempt the observed backend may be the rollback release.
        const backendObserved = outcome === "deployed" ? "after cutover" : "after unsuccessful cutover";
        console.log(JSON.stringify({
          round, loadStartedAt, backendObserved, backendStartedAt,
          backendRevision: /^[a-f0-9]{40}$/.test(backendRevision) ? backendRevision : null,
          startup: startupTimeline(logs),
        }));
      } catch {
        console.log(`cutover ${round}: backend startup diagnostics unavailable`);
      }
    }
    assert(outcome === "deployed", `cutover ${round} ended as ${outcome}`);
    checkDatabaseHost();
    const after = ids();
    assert(before.every((id, i) => id !== after[i]), "a container was not replaced, so there was no cutover to measure");
    errors.push(...failures.map((e) => `cutover ${round}: ${e}`));
    const proxied = Object.entries(measured).filter(([n]) => n.startsWith("Proxy")).map(([, m]) => m);
    const sum = (k) => proxied.reduce((n, m) => n + m[k], 0);
    const s = (ms) => `${(ms / 1000).toFixed(1)} s`;
    rows.push(`| ${round} | ${measured["API GET"].failed} of ${measured["API GET"].requests} | ${s(measured["API GET"].gapMs)} | ${s(measured["Web page"].gapMs)} | ${sum("failed")} of ${sum("requests")} | ${s(Math.max(...proxied.map((m) => m.slowestMs)))} |`);
  }
  await endJob();
  assert((await deploy({ sha: TO.sha, verify: true, deployState: "deployed" })) === "verified", "the deployed containers died with the job");

  const table = ["| Cutover | Direct API: failed | Direct API gap | Direct web gap | Through the proxy: failed | Slowest proxied answer |", "|---|---|---|---|---|---|", ...rows].join("\n");
  console.log(table);
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `### Cutover rehearsal\n\n${table}\n`);
  assert(!errors.length, errors.join("\n"));
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  if (process.argv[2] === "load") {
    const stop = load(JSON.parse(process.argv[3]));
    process.stdin.resume().on("end", async () => console.log(JSON.stringify(await stop())));
  } else await main();
}
