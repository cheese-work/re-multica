#!/usr/bin/env node
// Gates and records .github/workflows/cd-qualification.yml: `gate`, `host`, `evidence` and
// `verify <file>` read the environment. Installation names come from repository variables only.
import { createHash } from "node:crypto";
import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { basename } from "node:path";
import { fileURLToPath } from "node:url";

const SHA = /^[0-9a-f]{40}$/;
const DIGEST = /^sha256:[0-9a-f]{64}$/;
const LABEL = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
// Labels any self-hosted or hosted runner may carry; they cannot pin a host.
const GENERIC_LABELS = new Set(["self-hosted", "linux", "x64", "arm64", "windows", "macos"]);
// Stock release image names; qualification images must never overwrite them.
const RELEASE_IMAGES = new Set(["multica-backend", "multica-web", "multica-collab"]);
const list = (v) => (v ?? "").split(",").map((s) => s.trim()).filter(Boolean);

class GateError extends Error {}
const fail = (errors) => { if (errors.length) throw new GateError(errors.join("\n")); };

// Decides which commit to qualify. Pushes qualify the pushed main commit.
// Manual runs must start from main and may only name the configured pin.
export function gate(env) {
  const errors = [];
  const repo = env.GITHUB_REPOSITORY ?? "";
  if (!env.TRUSTED_REPOSITORY) errors.push("qualification is off: TRUSTED_REPOSITORY is not configured");
  else if (env.TRUSTED_REPOSITORY !== repo) errors.push(`untrusted repository ${repo}`);
  if (env.GITHUB_REF !== "refs/heads/main") errors.push(`untrusted ref ${env.GITHUB_REF}: only refs/heads/main qualifies`);
  const label = env.RUNNER_LABEL ?? "";
  if (!LABEL.test(label) || GENERIC_LABELS.has(label.toLowerCase())) errors.push("RUNNER_LABEL must be one host-specific runner label");
  const name = (repo.split("/")[1] ?? "").toLowerCase();
  if (RELEASE_IMAGES.has(`${name}-backend`)) errors.push(`${name}-backend would overwrite a release image`);

  let sha = "";
  if (env.GITHUB_EVENT_NAME === "push") {
    sha = env.GITHUB_SHA ?? "";
  } else if (env.GITHUB_EVENT_NAME === "workflow_dispatch") {
    sha = env.DISPATCH_SHA ?? "";
    if (!SHA.test(env.DISPATCH_PIN ?? "")) errors.push("manual runs are off: DISPATCH_PIN is not a full commit SHA");
    else if (sha !== env.DISPATCH_PIN) errors.push(`manual runs may only qualify the configured pin, not ${sha || "(empty)"}`);
    if (!list(env.DISPATCH_ACTORS).includes(env.GITHUB_ACTOR)) errors.push(`actor ${env.GITHUB_ACTOR} may not start a manual run`);
  } else {
    errors.push(`untrusted event ${env.GITHUB_EVENT_NAME}`);
  }
  if (!SHA.test(sha)) errors.push(`target ${sha || "(empty)"} is not a full lowercase commit SHA`);
  fail(errors);
  return { sha, backend: `${name}-backend`, web: `${name}-web` };
}

// Refuses to build anywhere but a self-hosted Linux amd64 runner with an amd64 Docker engine.
export function host(env) {
  const errors = [];
  if (env.RUNNER_ENVIRONMENT !== "self-hosted") errors.push(`runner environment ${env.RUNNER_ENVIRONMENT} is not self-hosted`);
  if (env.RUNNER_OS !== "Linux") errors.push(`runner OS ${env.RUNNER_OS} is not Linux`);
  if (env.RUNNER_ARCH !== "X64") errors.push(`runner arch ${env.RUNNER_ARCH} is not X64`);
  if (env.MACHINE !== "x86_64") errors.push(`machine ${env.MACHINE} is not x86_64`);
  if (!["amd64", "x86_64"].includes(env.DOCKER_ARCH)) errors.push(`Docker engine arch ${env.DOCKER_ARCH} is not amd64`);
  fail(errors);
}

// Checks one qualification tuple: one commit, two distinct image digests in
// the repository's own packages, and a checksummed CLI built from the same commit.
export function verify(ev, expected = {}) {
  const errors = [];
  if (ev.schema !== 1) errors.push("schema must be 1");
  if (!SHA.test(ev.source_sha ?? "")) errors.push("source_sha is not a full commit SHA");
  if (expected.sha && ev.source_sha !== expected.sha) errors.push(`source_sha ${ev.source_sha} != ${expected.sha}`);
  if (expected.repository && ev.repository !== expected.repository) errors.push(`repository ${ev.repository} != ${expected.repository}`);
  const [owner, name] = (ev.repository ?? "").toLowerCase().split("/");
  for (const kind of ["backend", "web"]) {
    const img = ev.images?.[kind] ?? {};
    if (img.image !== `ghcr.io/${owner}/${name}-${kind}`) errors.push(`${kind} image ${img.image} is not this repository's ${kind} package`);
    if (RELEASE_IMAGES.has(basename(img.image ?? ""))) errors.push(`${kind} image ${img.image} is a release package`);
    if (!DIGEST.test(img.digest ?? "")) errors.push(`${kind} digest ${img.digest} is not sha256`);
    if (img.revision !== ev.source_sha) errors.push(`${kind} revision label ${img.revision} != source_sha`);
  }
  if (ev.images?.backend?.digest && ev.images.backend.digest === ev.images?.web?.digest) errors.push("backend and web share one digest");
  if (ev.images?.backend?.embedded_commit !== ev.source_sha) errors.push("server binary does not embed the full source commit");
  const cli = ev.cli ?? {};
  if (cli.name !== "multica-linux-amd64") errors.push(`cli name ${cli.name} is not multica-linux-amd64`);
  if (!Number.isInteger(cli.size) || cli.size <= 0) errors.push("cli size must be a positive integer");
  if (!/^[0-9a-f]{64}$/.test(cli.sha256 ?? "")) errors.push("cli sha256 is not 64 hex characters");
  if (cli.build_commit !== ev.source_sha) errors.push("cli main.buildCommit is not the full source commit");
  fail(errors);
}

// Builds the evidence from files the build job produced, then verifies it.
function evidence(env) {
  const sha = env.TARGET_SHA;
  const cli = readFileSync(env.CLI_PATH);
  const embedded = (bytes) => (bytes.includes(Buffer.from(sha)) ? sha : "");
  const image = (K) => ({ image: env[`${K}_IMAGE`], digest: env[`${K}_DIGEST`], revision: env[`${K}_REVISION`], reused: env[`${K}_REUSED`] === "true" });
  const ev = {
    schema: 1, repository: env.GITHUB_REPOSITORY, source_sha: sha, version: env.BUILD_VERSION,
    run: { event: env.GITHUB_EVENT_NAME, workflow_sha: env.GITHUB_SHA, id: env.GITHUB_RUN_ID, attempt: env.GITHUB_RUN_ATTEMPT, runner: env.RUNNER_NAME },
    images: { backend: { ...image("BACKEND"), embedded_commit: embedded(readFileSync(env.SERVER_PATH)) }, web: image("WEB") },
    cli: { name: "multica-linux-amd64", size: cli.length, sha256: createHash("sha256").update(cli).digest("hex"), build_commit: embedded(cli) },
  };
  verify(ev, { sha, repository: env.GITHUB_REPOSITORY });
  writeFileSync(env.EVIDENCE_PATH, `${JSON.stringify(ev, null, 2)}\n`);
  return ev;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [cmd, file] = process.argv.slice(2);
  const env = process.env;
  const commands = {
    gate: () => {
      const lines = Object.entries(gate(env)).map(([k, v]) => `${k}=${v}\n`).join("");
      if (env.GITHUB_OUTPUT) appendFileSync(env.GITHUB_OUTPUT, lines);
      return lines;
    },
    host: () => (host(env), "host ok"),
    evidence: () => JSON.stringify(evidence(env), null, 2),
    verify: () => (verify(JSON.parse(readFileSync(file, "utf8")), { sha: env.TARGET_SHA, repository: env.GITHUB_REPOSITORY }), "ok"),
  };
  try {
    if (!commands[cmd]) throw new GateError("usage: cd-qualify.mjs gate|host|evidence|verify <file>");
    console.log(commands[cmd]());
  } catch (err) {
    if (!(err instanceof GateError)) throw err;
    for (const line of err.message.split("\n")) console.error(`::error::${line}`);
    process.exit(1);
  }
}
