import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const mod = await import(process.env.CD_QUALIFY_MODULE ?? "./cd-qualify.mjs");
const { gate, host, verify } = mod;
const SCRIPT = fileURLToPath(new URL("./cd-qualify.mjs", import.meta.url));

const SHA = "e".repeat(40);
const PIN = "a".repeat(40);
const D1 = `sha256:${"1".repeat(64)}`;
const D2 = `sha256:${"2".repeat(64)}`;

const push = (over = {}) => ({
  GITHUB_REPOSITORY: "acme/fork",
  TRUSTED_REPOSITORY: "acme/fork",
  GITHUB_REF: "refs/heads/main",
  GITHUB_EVENT_NAME: "push",
  GITHUB_SHA: SHA,
  GITHUB_ACTOR: "owner",
  RUNNER_LABEL: "builder-1",
  ...over,
});
const dispatch = (over = {}) =>
  push({ GITHUB_EVENT_NAME: "workflow_dispatch", DISPATCH_SHA: PIN, DISPATCH_PIN: PIN, DISPATCH_ACTORS: "owner, ops", ...over });

const goodHost = {
  RUNNER_ENVIRONMENT: "self-hosted",
  RUNNER_OS: "Linux",
  RUNNER_ARCH: "X64",
  MACHINE: "x86_64",
  DOCKER_ARCH: "amd64",
};

const tuple = (over = {}) => ({
  schema: 1,
  repository: "acme/fork",
  source_sha: SHA,
  images: {
    backend: { image: "ghcr.io/acme/fork-backend", digest: D1, revision: SHA, embedded_commit: SHA },
    web: { image: "ghcr.io/acme/fork-web", digest: D2, revision: SHA },
  },
  cli: { name: "multica-linux-amd64", size: 1024, sha256: "f".repeat(64), build_commit: SHA },
  ...over,
});

test("valid main push qualifies the pushed commit into this repository's packages", () => {
  assert.deepEqual(gate(push()), { sha: SHA, backend: "fork-backend", web: "fork-web" });
});

test("valid manual run from main qualifies only the configured pin", () => {
  assert.equal(gate(dispatch()).sha, PIN);
});

for (const [name, env, msg] of [
  ["unconfigured repository is off", push({ TRUSTED_REPOSITORY: "" }), /qualification is off/],
  ["fork repository", push({ GITHUB_REPOSITORY: "evil/fork" }), /untrusted repository/],
  ["branch ref", push({ GITHUB_REF: "refs/heads/feature" }), /untrusted ref/],
  ["tag ref", push({ GITHUB_REF: "refs/tags/v1.0.0" }), /untrusted ref/],
  ["pull request event", push({ GITHUB_EVENT_NAME: "pull_request" }), /untrusted event/],
  ["pull_request_target event", push({ GITHUB_EVENT_NAME: "pull_request_target" }), /untrusted event/],
  ["missing runner label", push({ RUNNER_LABEL: "" }), /host-specific runner label/],
  ["generic runner label", push({ RUNNER_LABEL: "self-hosted" }), /host-specific runner label/],
  ["label with spaces", push({ RUNNER_LABEL: "a b" }), /host-specific runner label/],
  ["short push SHA", push({ GITHUB_SHA: "eeadfcbe" }), /not a full lowercase commit SHA/],
  ["repository named like the release images", push({ GITHUB_REPOSITORY: "acme/multica", TRUSTED_REPOSITORY: "acme/multica" }), /overwrite a release image/],
  ["manual run of an arbitrary commit", dispatch({ DISPATCH_SHA: "b".repeat(40) }), /only qualify the configured pin/],
  ["manual run of a branch name", dispatch({ DISPATCH_SHA: "main" }), /only qualify the configured pin/],
  ["manual run without a pin", dispatch({ DISPATCH_PIN: "" }), /manual runs are off/],
  ["manual run with a short pin", dispatch({ DISPATCH_PIN: "aaaa", DISPATCH_SHA: "aaaa" }), /manual runs are off/],
  ["manual run from a branch", dispatch({ GITHUB_REF: "refs/heads/other" }), /untrusted ref/],
  ["manual run by another actor", dispatch({ GITHUB_ACTOR: "bot" }), /may not start a manual run/],
  ["manual run with no allowed actors", dispatch({ DISPATCH_ACTORS: "" }), /may not start a manual run/],
]) {
  test(`gate refuses: ${name}`, () => assert.throws(() => gate(env), msg));
}

test("host accepts a self-hosted Linux amd64 runner", () => {
  assert.doesNotThrow(() => host(goodHost));
});

for (const [name, over, msg] of [
  ["hosted runner", { RUNNER_ENVIRONMENT: "github-hosted" }, /not self-hosted/],
  ["macOS runner", { RUNNER_OS: "macOS" }, /not Linux/],
  ["arm64 runner", { RUNNER_ARCH: "ARM64" }, /not X64/],
  ["arm64 machine", { MACHINE: "aarch64" }, /not x86_64/],
  ["arm64 Docker engine", { DOCKER_ARCH: "arm64" }, /not amd64/],
  ["missing Docker engine", { DOCKER_ARCH: "" }, /not amd64/],
]) {
  test(`host refuses: ${name}`, () => assert.throws(() => host({ ...goodHost, ...over }), msg));
}

test("verify accepts one commit, two digests and a checksummed CLI", () => {
  assert.doesNotThrow(() => verify(tuple(), { sha: SHA, repository: "acme/fork" }));
});

const img = (kind, over) => {
  const t = tuple();
  t.images[kind] = { ...t.images[kind], ...over };
  return t;
};
for (const [name, ev, msg] of [
  ["short source SHA", tuple({ source_sha: "eeadfcbe" }), /not a full commit SHA/],
  ["release backend package", img("backend", { image: "ghcr.io/acme/multica-backend" }), /not this repository's backend package/],
  ["another owner's web package", img("web", { image: "ghcr.io/other/fork-web" }), /not this repository's web package/],
  ["tag instead of digest", img("web", { digest: "latest" }), /web digest latest is not sha256/],
  ["shared digest", img("web", { digest: D1 }), /share one digest/],
  ["stale revision label", img("web", { revision: PIN }), /web revision label/],
  ["server without the full commit", img("backend", { embedded_commit: "" }), /server binary does not embed/],
  ["CLI without main.buildCommit", tuple({ cli: { ...tuple().cli, build_commit: "unknown" } }), /main.buildCommit/],
  ["CLI without checksum", tuple({ cli: { ...tuple().cli, sha256: "" } }), /cli sha256/],
  ["empty CLI", tuple({ cli: { ...tuple().cli, size: 0 } }), /cli size/],
  ["unknown schema", tuple({ schema: 2 }), /schema must be 1/],
]) {
  test(`verify refuses a bad tuple: ${name}`, () => assert.throws(() => verify(ev), msg));
}
for (const [name, expected, msg] of [
  ["another commit", { sha: PIN }, /source_sha .* !=/],
  ["another repository", { repository: "acme/other" }, /repository .* !=/],
]) {
  test(`verify refuses a tuple for ${name}`, () => assert.throws(() => verify(tuple(), expected), msg));
}

test("evidence command records digests, embedded commits and the CLI checksum", () => {
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-"));
  const cli = join(dir, "multica-linux-amd64");
  const server = join(dir, "server");
  writeFileSync(cli, `\0binary main.buildCommit=${SHA}\0`);
  writeFileSync(server, `\0binary main.commit=${SHA}\0`);
  const env = {
    ...process.env,
    GITHUB_REPOSITORY: "acme/fork",
    GITHUB_EVENT_NAME: "push",
    TARGET_SHA: SHA,
    CLI_PATH: cli,
    SERVER_PATH: server,
    EVIDENCE_PATH: join(dir, "evidence.json"),
    BACKEND_IMAGE: "ghcr.io/acme/fork-backend",
    BACKEND_DIGEST: D1,
    BACKEND_REVISION: SHA,
    WEB_IMAGE: "ghcr.io/acme/fork-web",
    WEB_DIGEST: D2,
    WEB_REVISION: SHA,
  };
  execFileSync(process.execPath, [SCRIPT, "evidence"], { env });
  const ev = JSON.parse(readFileSync(env.EVIDENCE_PATH, "utf8"));
  assert.equal(ev.cli.sha256, execFileSync("sha256sum", [cli]).toString().split(" ")[0]);
  assert.equal(ev.cli.size, readFileSync(cli).length);
  assert.equal(ev.images.backend.embedded_commit, SHA);
  execFileSync(process.execPath, [SCRIPT, "verify", env.EVIDENCE_PATH], { env });

  writeFileSync(server, "\0binary main.commit=unknown\0");
  const red = spawnSync(process.execPath, [SCRIPT, "evidence"], { env, encoding: "utf8" });
  assert.equal(red.status, 1);
  assert.match(red.stderr, /::error::server binary does not embed the full source commit/);
});

test("gate command fails closed with workflow errors and writes no output", () => {
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-"));
  const out = join(dir, "out");
  writeFileSync(out, "");
  const env = { ...process.env, ...push({ GITHUB_REF: "refs/pull/1/merge" }), GITHUB_OUTPUT: out };
  const red = spawnSync(process.execPath, [SCRIPT, "gate"], { env, encoding: "utf8" });
  assert.equal(red.status, 1);
  assert.match(red.stderr, /::error::untrusted ref/);
  assert.equal(readFileSync(out, "utf8"), "");

  execFileSync(process.execPath, [SCRIPT, "gate"], { env: { ...process.env, ...push(), GITHUB_OUTPUT: out } });
  assert.equal(readFileSync(out, "utf8"), `sha=${SHA}\nbackend=fork-backend\nweb=fork-web\n`);
});
