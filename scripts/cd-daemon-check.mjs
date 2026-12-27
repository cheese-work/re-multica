#!/usr/bin/env node
// Observation only: never restarts a daemon or participates in server rollback.
import { spawnSync } from "node:child_process";
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { stamp } from "./cd-qualify.mjs";

export const GRACE_SECONDS = 1800;
const SHA = /^[0-9a-f]{40}$/;
const VERSION = /^\d+\.\d+\.\d+-\d{8}-\d{4}$/;
// Only emit bounded labels/versions, never raw subprocess output or exception text.
const label = v => String(v ?? "unknown").replace(/[^a-zA-Z0-9_. -]/g, "_").slice(0, 120);
export function assess({ pin, hosts, runtimes, mirror, elapsed, contains = () => false, now = Date.now() }) {
  let red = false, pending = false;
  const lines = [];
  const bad = text => { red = true; lines.push(`FAIL ${text}`); };
  if (!VERSION.test(pin ?? "")) bad("server pin is unavailable");
  if (!mirror || mirror.version !== pin || !mirror.assets?.some(a => a.os === "linux" && a.arch === "amd64" &&
      /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(a.name) && /^[a-f0-9]{64}$/.test(a.sha256)))
    bad(`mirror version ${label(VERSION.test(mirror?.version ?? "") ? mirror.version : "unknown")}; expected ${label(pin)} with linux/amd64 asset`);
  if (!Array.isArray(hosts) || !hosts.length || !Array.isArray(runtimes)) {
    bad("expected Linux host inventory or runtime list is unavailable");
    return { red, pending, lines };
  }
  for (const host of hosts) {
    const rows = runtimes.filter(r => r.daemon_id === host.daemonID);
    const fresh = rows.filter(r => r.status === "online" && Number.isFinite(Date.parse(r.last_seen_at)) &&
      now - Date.parse(r.last_seen_at) < 180_000 && now >= Date.parse(r.last_seen_at));
    // Historical provider rows can outlive the daemon version they reported.
    const observed = fresh.length ? fresh : rows;
    const versions = [...new Set(observed.map(r => r.metadata?.cli_version ?? "unknown"))];
    const follows = observed.length && observed.every(r => r.metadata?.update_source === "server");
    const current = fresh.length && follows && versions.every(v => v === pin || contains(v));
    const text = `${label(host.name)}: installed ${versions.map(v => VERSION.test(v) ? v : "unknown").join(", ") || "unknown"}; pin ${label(pin)}`;
    if (current) lines.push(`PASS ${text}`);
    else {
      const why = !fresh.length ? "offline or missing (not verified)" : !follows ? "server update source not reported" : "lagging or ancestry unproved";
      if (elapsed < GRACE_SECONDS) { pending = true; lines.push(`WAIT ${text}; ${why}; idle-only grace ${GRACE_SECONDS}s`); }
      else bad(`${text}; ${why}; idle-only grace ${GRACE_SECONDS}s expired`);
    }
  }
  return { red, pending, lines };
}

export async function observe(env, { run = spawnSync, fetchImpl = fetch, log = console.log } = {}) {
  const cfg = Object.fromEntries(readFileSync(env.HOST_CONFIG, "utf8").split("\n").map(l => l.match(/^([A-Z_]+)=(.*)$/)).filter(Boolean).map(m => [m[1], m[2]]));
  const exec = (cmd, args) => {
    const r = run(cmd, args, { encoding: "utf8", timeout: 60_000, maxBuffer: 16 * 1024 * 1024 });
    if (r.error || r.status !== 0) throw new Error("observation command failed");
    return r.stdout.trim();
  };
  if (!cfg.DAEMON_CHECK_CLI || !cfg.DAEMON_CHECK_PROFILE || !cfg.DAEMON_CHECK_HOSTS || !SHA.test(env.CANDIDATE_SHA ?? ""))
    throw new Error("observation configuration missing");
  const hosts = JSON.parse(cfg.DAEMON_CHECK_HOSTS);
  if (!Array.isArray(hosts) || !hosts.length || hosts.some(h => !h.name || !h.daemonID)) throw new Error("invalid inventory");
  const podman = cfg.PODMAN || "podman";
  const health = async () => {
    const res = await fetchImpl(cfg.HEALTH_URL, { signal: AbortSignal.timeout(10_000), redirect: "error" });
    if (!res.ok) throw new Error("health unavailable");
    const h = await res.json();
    if (h.status !== "ok" || h.commit !== env.CANDIDATE_SHA) throw new Error("deployment changed during observation");
    return h;
  };
  const initial = await health();
  // Qualification stamps versions from commit time. Require a unique matching commit,
  // and ancestry, rather than trusting a lexically greater version (or a fork).
  const contains = version => {
    if (!VERSION.test(version)) return false;
    const matches = [];
    for (const line of exec("git", ["log", "--all", "--format=%H %cI"]).split("\n")) {
      const [sha, date] = line.split(" ");
      if (!SHA.test(sha) || !stamp("0.0.0", date).endsWith(version.slice(version.indexOf("-")))) continue;
      try {
        const release = JSON.parse(exec("git", ["show", `${sha}:apps/web/package.json`])).version;
        if (stamp(release, date) === version) matches.push(sha);
      } catch { /* Not a qualified source tree. */ }
    }
    return matches.length === 1 && run("git", ["merge-base", "--is-ancestor", env.CANDIDATE_SHA, matches[0]]).status === 0;
  };
  const sample = async elapsed => {
    const h = await health();
    if (h.version !== initial.version) throw new Error("server pin changed");
    let mirror = null;
    try {
      mirror = JSON.parse(exec(podman, ["exec", cfg.BACKEND_CONTAINER, "cat", "/app/daemon-releases/manifest.json"]));
      const asset = mirror.assets?.find(a => a.os === "linux" && a.arch === "amd64");
      if (!asset || !/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(asset.name) || mirror.source !== env.GITHUB_REPOSITORY ||
          exec(podman, ["exec", cfg.BACKEND_CONTAINER, "sha256sum", `/app/daemon-releases/${asset.name}`]).split(/\s/)[0] !== asset.sha256) mirror = null;
    } catch { mirror = null; }
    const runtimes = JSON.parse(exec(cfg.DAEMON_CHECK_CLI, ["--profile", cfg.DAEMON_CHECK_PROFILE, "runtime", "list", "--output", "json"]));
    return assess({ pin: h.version, hosts, runtimes, mirror, elapsed, contains });
  };
  // The hosted grace job already waited; never occupy a deploy runner while idle.
  const result = await sample(GRACE_SECONDS);
  result.lines.forEach(log);
  if (env.GITHUB_STEP_SUMMARY) appendFileSync(env.GITHUB_STEP_SUMMARY, `### Daemon pin observation\n\n${result.lines.join("\n\n")}\n`);
  return result.red ? 1 : 0;
}
if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  try { process.exitCode = await observe(process.env); }
  catch { console.error("::error::Daemon pin observation unavailable; check private host config, CLI access and deployed server. No host was changed."); process.exitCode = 1; }
}
