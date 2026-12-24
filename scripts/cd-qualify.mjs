#!/usr/bin/env node
// Gates and records .github/workflows/cd-qualification.yml: `gate`, `host`, `completed`,
// `probe <ref>`, `stamp <package.json>`, `evidence` and `verify <file>` read the environment. Installation names
// (repository, runner label and names, pin, actors) come from repository variables only.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { appendFileSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const SHA = /^[0-9a-f]{40}$/;
const DIGEST = /^sha256:[0-9a-f]{64}$/;
const VERSION = /^\d+\.\d+\.\d+-\d{8}-\d{4}$/;
const LABEL = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
// Labels any self-hosted or hosted runner may carry; they cannot pin a host.
const GENERIC_LABELS = new Set(["self-hosted", "linux", "x64", "arm64", "windows", "macos"]);
// Stock release image names; qualification images must never overwrite them.
const RELEASE_IMAGES = new Set(["multica-backend", "multica-web", "multica-collab"]);
// Only the registry's own "<ref>: not found" line counts as absent; anything else is an error.
const absent = (ref, err = "") => new RegExp(`^(ERROR: )?${ref.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}: not found$`, "m").test(err);
const list = (v) => (v ?? "").split(",").map((s) => s.trim()).filter(Boolean);
const sha256 = (bytes) => createHash("sha256").update(bytes).digest("hex");

export class GateError extends Error {}
const fail = (errors) => { if (errors.length) throw new GateError(errors.join("\n")); };

// Decides which commit to qualify: the one a deployment slot of cd-deploy.yml chose, or by manual
// run from main only the configured pin. Manual runs and every rerun (attempt > 1) need listed actors.
export function gate(env) {
  const errors = [];
  const repo = env.GITHUB_REPOSITORY ?? "";
  if (!env.TRUSTED_REPOSITORY) errors.push("qualification is off: TRUSTED_REPOSITORY is not configured");
  else if (env.TRUSTED_REPOSITORY !== repo) errors.push(`untrusted repository ${repo}`);
  if (env.GITHUB_REF !== "refs/heads/main") errors.push(`untrusted ref ${env.GITHUB_REF}: only refs/heads/main qualifies`);
  else if (env.GITHUB_REF_PROTECTED !== "true") errors.push("main is not protected by a branch rule or ruleset");
  const label = env.RUNNER_LABEL ?? "";
  if (!LABEL.test(label) || GENERIC_LABELS.has(label.toLowerCase())) errors.push("RUNNER_LABEL must be one host-specific runner label");
  const name = (repo.split("/")[1] ?? "").toLowerCase();
  if (RELEASE_IMAGES.has(`${name}-backend`)) errors.push(`${name}-backend would overwrite a release image`);

  const allowed = list(env.ALLOWED_ACTORS);
  const trigger = env.GITHUB_TRIGGERING_ACTOR || env.GITHUB_ACTOR;
  const attempt = env.GITHUB_RUN_ATTEMPT ?? "";
  if (!/^[1-9][0-9]*$/.test(attempt)) errors.push(`unknown run attempt ${attempt}`);
  let sha = "";
  if (["schedule", "workflow_run"].includes(env.GITHUB_EVENT_NAME)) {
    sha = env.DISPATCH_SHA ?? "";
    if (attempt !== "1" && !allowed.includes(trigger)) errors.push(`actor ${trigger} may not rerun qualification`);
  } else if (env.GITHUB_EVENT_NAME === "workflow_dispatch") {
    sha = env.DISPATCH_SHA ?? "";
    if (!SHA.test(env.DISPATCH_PIN ?? "")) errors.push("manual runs are off: DISPATCH_PIN is not a full commit SHA");
    else if (sha !== env.DISPATCH_PIN) errors.push(`manual runs may only qualify the configured pin, not ${sha || "(empty)"}`);
    for (const who of new Set([env.GITHUB_ACTOR, trigger])) if (!allowed.includes(who)) errors.push(`actor ${who} may not start or rerun a manual run`);
  } else {
    errors.push(`untrusted event ${env.GITHUB_EVENT_NAME}`);
  }
  if (!SHA.test(sha)) errors.push(`target ${sha || "(empty)"} is not a full lowercase commit SHA`);
  fail(errors);
  return { sha, backend: `${name}-backend`, web: `${name}-web` };
}

// Refuses any runner but a listed self-hosted Linux amd64 runner with an amd64 Docker
// engine. The runner-name list is independent of the label that scheduled the job.
export function host(env) {
  const [errors, name] = [[], env.RUNNER_NAME ?? ""];
  const listed = (n) => (n.endsWith("*") ? n.length > 1 && name.startsWith(n.slice(0, -1)) : n === name);
  if (!list(env.ALLOWED_RUNNERS).some(listed)) errors.push(`runner ${name} is not a listed build runner`);
  if (env.RUNNER_ENVIRONMENT !== "self-hosted") errors.push(`runner environment ${env.RUNNER_ENVIRONMENT} is not self-hosted`);
  if (env.RUNNER_OS !== "Linux") errors.push(`runner OS ${env.RUNNER_OS} is not Linux`);
  if (env.RUNNER_ARCH !== "X64") errors.push(`runner arch ${env.RUNNER_ARCH} is not X64`);
  if (env.MACHINE !== "x86_64") errors.push(`machine ${env.MACHINE} is not x86_64`);
  if (!["amd64", "x86_64"].includes(env.DOCKER_ARCH)) errors.push(`Docker engine arch ${env.DOCKER_ARCH} is not amd64`);
  fail(errors);
}

// Returns the registry digest of ref, "" only when the registry says it is absent, and
// throws on timeouts, auth, rate limits and every other failure.
export function probe(ref, run = spawnSync) {
  const r = run("docker", ["buildx", "imagetools", "inspect", ref, "--format", "{{json .Manifest}}"], { encoding: "utf8", timeout: 120_000 });
  if (r.error) throw new GateError(`registry lookup for ${ref} failed: ${r.error.message}`);
  if (r.status !== 0) {
    if (absent(ref, r.stderr ?? "")) return "";
    throw new GateError(`registry lookup for ${ref} failed: ${(r.stderr ?? "").trim().split("\n").pop()}`);
  }
  const digest = JSON.parse(r.stdout).digest ?? "";
  if (!DIGEST.test(digest)) throw new GateError(`registry returned digest ${digest} for ${ref}`);
  return digest;
}

// Returns the successful run that uploaded an unexpired tuple for the target, or "". A record
// from a cancelled or failed run does not count: cd-deploy.mjs would refuse it.
export async function completed(env, fetchImpl = fetch) {
  const read = async (path, what) => {
    const url = `${env.GITHUB_API_URL}/repos/${env.GITHUB_REPOSITORY}/actions/${path}`;
    const res = await fetchImpl(url, { headers: { authorization: `Bearer ${env.GH_TOKEN}`, accept: "application/vnd.github+json" } });
    if (!res.ok) throw new GateError(`${what} lookup failed with HTTP ${res.status}`);
    return res.json();
  };
  const { artifacts = [] } = await read(`artifacts?per_page=100&name=cd-qualification-${env.TARGET_SHA}`, "artifact");
  for (const a of artifacts.filter((a) => !a.expired)) {
    const id = a.workflow_run?.id;
    if ((await read(`runs/${id}`, "run")).conclusion === "success") return String(id);
  }
  return "";
}

// Fork version <release>-<YYYYMMDD-HHMM>: the tracked release (the web package version, bumped
// with each upstream release; tags may be absent) plus the commit time in ICT (fixed UTC+7). The
// commit time, not the build time, keeps a rebuilt or reused artifact of one commit on one
// version, and versions sort by commit time. The full commit is recorded separately.
export function stamp(release, date) {
  const ms = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]\d{2}:\d{2})$/.test(date ?? "") ? Date.parse(date) : NaN;
  fail([...(/^\d+\.\d+\.\d+$/.test(release ?? "") ? [] : [`release ${release} is not X.Y.Z`]), ...(Number.isNaN(ms) ? [`commit date ${date} is not an ISO 8601 time with a zone`] : [])]);
  const [day, time] = new Date(ms + 7 * 3600e3).toISOString().split("T");
  return `${release}-${day.replaceAll("-", "")}-${time.slice(0, 5).replace(":", "")}`;
}

// Reads one -X main.<name>= value from `go version -m` output: the linker flags the build used.
export function ldflag(buildinfo, name) {
  const flags = buildinfo.match(/^\tbuild\t-ldflags=(.*)$/m)?.[1] ?? "";
  return flags.match(new RegExp(`-X[ =]main\\.${name}=([^\\s"]+)`))?.[1] ?? "";
}

// Checks one qualification tuple: one commit, two distinct image digests in the
// repository's own packages, and a checksummed CLI linked with the same commit. Given the
// CLI bytes, it also checks the file against the receipt.
export function verify(ev, expected = {}, cli) {
  const errors = [];
  if (ev.schema !== 1) errors.push("schema must be 1");
  if (!SHA.test(ev.source_sha ?? "")) errors.push("source_sha is not a full commit SHA");
  if (expected.sha && ev.source_sha !== expected.sha) errors.push(`source_sha ${ev.source_sha} != ${expected.sha}`);
  if (!VERSION.test(ev.version ?? "")) errors.push(`version ${ev.version} is not <release>-<YYYYMMDD-HHMM>`);
  if (expected.repository && ev.repository !== expected.repository) errors.push(`repository ${ev.repository} != ${expected.repository}`);
  const [owner, name] = (ev.repository ?? "").toLowerCase().split("/");
  for (const kind of ["backend", "web"]) {
    const img = ev.images?.[kind] ?? {};
    if (img.image !== `ghcr.io/${owner}/${name}-${kind}`) errors.push(`${kind} image ${img.image} is not this repository's ${kind} package`);
    if (!DIGEST.test(img.digest ?? "")) errors.push(`${kind} digest ${img.digest} is not sha256`);
    if (img.revision !== ev.source_sha) errors.push(`${kind} revision label ${img.revision} != source_sha`);
    if (img.version !== ev.version) errors.push(`${kind} version label ${img.version} != version`);
  }
  if (ev.images?.backend?.digest && ev.images.backend.digest === ev.images?.web?.digest) errors.push("backend and web share one digest");
  if (ev.images?.backend?.embedded_commit !== ev.source_sha) errors.push("server main.commit is not linked as the full source commit");
  if (ev.images?.backend?.embedded_version !== ev.version) errors.push("server main.version is not linked as the version");
  const c = ev.cli ?? {};
  if (c.name !== "multica-linux-amd64") errors.push(`cli name ${c.name} is not multica-linux-amd64`);
  if (!Number.isInteger(c.size) || c.size <= 0) errors.push("cli size must be a positive integer");
  if (!/^[0-9a-f]{64}$/.test(c.sha256 ?? "")) errors.push("cli sha256 is not 64 hex characters");
  if (c.build_commit !== ev.source_sha) errors.push("cli main.buildCommit is not linked as the full source commit");
  if (c.commit !== ev.source_sha?.slice(0, 7)) errors.push("cli main.commit is not linked as the short source commit");
  if (c.version !== ev.version) errors.push("cli main.version is not linked as the version");
  if (cli && (cli.length !== c.size || sha256(cli) !== c.sha256)) errors.push("CLI file does not match the receipt size and sha256");
  fail(errors);
}

// Builds the evidence from files the build job produced, then verifies it. A commit or version
// counts as linked only when the build's linker flags set it and the binary carries that value.
function evidence(env) {
  const sha = env.TARGET_SHA;
  const cli = readFileSync(env.CLI_PATH);
  const server = readFileSync(env.SERVER_PATH);
  const linked = (info, field, bytes, v = ldflag(readFileSync(info, "utf8"), field)) => (v && bytes.includes(Buffer.from(v)) ? v : "");
  const image = (K) => ({ image: env[`${K}_IMAGE`], digest: env[`${K}_DIGEST`], revision: env[`${K}_REVISION`], version: env[`${K}_VERSION`], reused: env[`${K}_REUSED`] === "true" });
  const ev = {
    schema: 1, repository: env.GITHUB_REPOSITORY, source_sha: sha, version: env.BUILD_VERSION,
    run: { event: env.GITHUB_EVENT_NAME, workflow_sha: env.GITHUB_SHA, id: env.GITHUB_RUN_ID, attempt: env.GITHUB_RUN_ATTEMPT, runner: env.RUNNER_NAME },
    images: { backend: { ...image("BACKEND"), embedded_commit: linked(env.SERVER_BUILDINFO, "commit", server), embedded_version: linked(env.SERVER_BUILDINFO, "version", server) }, web: image("WEB") },
    cli: { name: "multica-linux-amd64", size: cli.length, sha256: sha256(cli), build_commit: linked(env.CLI_BUILDINFO, "buildCommit", cli), commit: linked(env.CLI_BUILDINFO, "commit", cli), version: linked(env.CLI_BUILDINFO, "version", cli) },
  };
  verify(ev, { sha, repository: env.GITHUB_REPOSITORY }, cli);
  writeFileSync(env.EVIDENCE_PATH, `${JSON.stringify(ev, null, 2)}\n`);
  return ev;
}

// Compare both real paths: Node may or may not resolve symlinks in import.meta.url and argv[1]
// (--preserve-symlinks-main), and a skipped command would exit 0.
if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  const [cmd, arg] = process.argv.slice(2);
  const env = process.env;
  const output = (lines) => (env.GITHUB_OUTPUT && appendFileSync(env.GITHUB_OUTPUT, lines), lines);
  const commands = {
    gate: () => output(Object.entries(gate(env)).map(([k, v]) => `${k}=${v}\n`).join("")),
    host: () => (host(env), "host ok"),
    completed: async (run = "") => ((run = await completed(env)) ? fail([`${env.TARGET_SHA} was already qualified by run ${run}; nothing rebuilt`]) : "not qualified yet"),
    probe: () => probe(arg) || "absent",
    stamp: () => stamp(JSON.parse(readFileSync(arg, "utf8")).version, env.COMMIT_DATE),
    evidence: () => JSON.stringify(evidence(env), null, 2),
    verify: (cli = env.CLI_PATH && readFileSync(env.CLI_PATH)) =>
      (verify(JSON.parse(readFileSync(arg, "utf8")), { sha: env.TARGET_SHA, repository: env.GITHUB_REPOSITORY }, cli || undefined), "ok"),
  };
  try {
    if (!commands[cmd]) throw new GateError("usage: cd-qualify.mjs gate|host|completed|probe <ref>|stamp <package.json>|evidence|verify <file>");
    console.log(await commands[cmd]());
  } catch (err) {
    if (!(err instanceof GateError)) throw err;
    for (const line of err.message.split("\n")) console.error(`::error::${line}`);
    process.exit(1);
  }
}
