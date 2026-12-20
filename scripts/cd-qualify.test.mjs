import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const mod = await import(process.env.CD_QUALIFY_MODULE ?? "./cd-qualify.mjs");
const { gate, host, verify, probe, completed, ldflag, stamp } = mod;
const SCRIPT = fileURLToPath(new URL("./cd-qualify.mjs", import.meta.url));

// Subprocess fixtures never inherit the runner's own GitHub, runner or qualification variables.
const OWN = /^(GITHUB_|RUNNER_|CD_|ALLOWED_|DISPATCH_|TRUSTED_|TARGET_|BUILD_|BACKEND_|WEB_|CLI_|SERVER_|EVIDENCE_|MACHINE$|DOCKER_ARCH$)/;
const childEnv = (over, parent = process.env) => ({ ...Object.fromEntries(Object.entries(parent).filter(([k]) => !OWN.test(k))), ...over });

const SHA = "e".repeat(40);
const PIN = "a".repeat(40);
const D1 = `sha256:${"1".repeat(64)}`;
const D2 = `sha256:${"2".repeat(64)}`;
const VER = "0.17.0-20261220-2335";

const push = (over = {}) => ({
  GITHUB_REPOSITORY: "acme/fork",
  TRUSTED_REPOSITORY: "acme/fork",
  GITHUB_REF: "refs/heads/main",
  GITHUB_REF_PROTECTED: "true",
  GITHUB_EVENT_NAME: "push",
  GITHUB_SHA: SHA,
  GITHUB_ACTOR: "owner",
  GITHUB_TRIGGERING_ACTOR: "owner",
  GITHUB_RUN_ATTEMPT: "1",
  RUNNER_LABEL: "builder-1",
  ...over,
});
const dispatch = (over = {}) =>
  push({ GITHUB_EVENT_NAME: "workflow_dispatch", DISPATCH_SHA: PIN, DISPATCH_PIN: PIN, ALLOWED_ACTORS: "owner, ops", ...over });

const goodHost = {
  RUNNER_NAME: "builder-07",
  ALLOWED_RUNNERS: "builder-0*, spare",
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
  version: VER,
  images: {
    backend: { image: "ghcr.io/acme/fork-backend", digest: D1, revision: SHA, version: VER, embedded_commit: SHA, embedded_version: VER },
    web: { image: "ghcr.io/acme/fork-web", digest: D2, revision: SHA, version: VER },
  },
  cli: { name: "multica-linux-amd64", size: 1024, sha256: "f".repeat(64), build_commit: SHA, commit: SHA.slice(0, 7), version: VER },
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
  ["manual run by another actor", dispatch({ GITHUB_ACTOR: "bot" }), /may not start or rerun a manual run/],
  ["manual run with no allowed actors", dispatch({ ALLOWED_ACTORS: "" }), /may not start or rerun a manual run/],
  ["unprotected main", push({ GITHUB_REF_PROTECTED: "false" }), /main is not protected/],
  ["main without protection data", push({ GITHUB_REF_PROTECTED: undefined }), /main is not protected/],
  ["manual rerun by an unlisted initiator", dispatch({ GITHUB_TRIGGERING_ACTOR: "intruder" }), /actor intruder may not start or rerun/],
  ["push rerun by an unlisted initiator", push({ GITHUB_TRIGGERING_ACTOR: "intruder", GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "owner" }), /actor intruder may not rerun/],
  ["unlisted push actor rerunning their own run", push({ GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "ops" }), /actor owner may not rerun/],
  ["unlisted push actor on a later attempt", push({ GITHUB_RUN_ATTEMPT: "7", ALLOWED_ACTORS: "" }), /actor owner may not rerun/],
  ["missing run attempt", push({ GITHUB_RUN_ATTEMPT: undefined }), /run attempt/],
  ["malformed run attempt", push({ GITHUB_RUN_ATTEMPT: "0" }), /run attempt/],
]) {
  test(`gate refuses: ${name}`, () => assert.throws(() => gate(env), msg));
}

test("host accepts a listed self-hosted Linux amd64 runner, by exact name or prefix", () => {
  assert.doesNotThrow(() => host(goodHost));
  assert.doesNotThrow(() => host({ ...goodHost, RUNNER_NAME: "spare" }));
});

test("push rerun by a listed actor and a manual rerun by a listed initiator still qualify", () => {
  assert.equal(gate(push({ GITHUB_TRIGGERING_ACTOR: "ops", GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "ops" })).sha, SHA);
  assert.equal(gate(push({ GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "owner" })).sha, SHA);
  assert.equal(gate(push({ ALLOWED_ACTORS: "" })).sha, SHA, "a first push attempt needs no listed actor");
  assert.equal(gate(dispatch({ GITHUB_TRIGGERING_ACTOR: "ops" })).sha, PIN);
});

for (const [name, over, msg] of [
  ["hosted runner", { RUNNER_ENVIRONMENT: "github-hosted" }, /not self-hosted/],
  ["amd64 runner that carries the label but is not listed", { RUNNER_NAME: "other-x64" }, /not a listed build runner/],
  ["runner list unset", { ALLOWED_RUNNERS: "" }, /not a listed build runner/],
  ["bare wildcard in the runner list", { ALLOWED_RUNNERS: "*" }, /not a listed build runner/],
  ["exact entry is not a prefix", { ALLOWED_RUNNERS: "builder-0" }, /not a listed build runner/],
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
  ["server without the full commit", img("backend", { embedded_commit: "" }), /server main.commit is not linked/],
  ["CLI without main.buildCommit", tuple({ cli: { ...tuple().cli, build_commit: "unknown" } }), /main.buildCommit/],
  ["CLI with the wrong short main.commit", tuple({ cli: { ...tuple().cli, commit: "unknown" } }), /cli main.commit/],
  ["CLI without checksum", tuple({ cli: { ...tuple().cli, sha256: "" } }), /cli sha256/],
  ["empty CLI", tuple({ cli: { ...tuple().cli, size: 0 } }), /cli size/],
  ["unknown schema", tuple({ schema: 2 }), /schema must be 1/],
  ["static fork version", tuple({ version: "v0.17.0-fork" }), /version v0.17.0-fork is not <release>-<YYYYMMDD-HHMM>/],
  ["git describe version", tuple({ version: "v0.17.0-20-geeadfcbe39" }), /is not <release>-<YYYYMMDD-HHMM>/],
  ["web image labelled with another version", img("web", { version: "0.17.0-20261220-2334" }), /web version label/],
  ["backend image without a version label", img("backend", { version: "" }), /backend version label/],
  ["server linked with another version", img("backend", { embedded_version: "v0.17.0-fork" }), /server main.version is not linked/],
  ["CLI linked with another version", tuple({ cli: { ...tuple().cli, version: "dev" } }), /cli main.version is not linked/],
]) {
  test(`verify refuses a bad tuple: ${name}`, () => assert.throws(() => verify(ev), msg));
}
for (const [name, expected, msg] of [
  ["another commit", { sha: PIN }, /source_sha .* !=/],
  ["another repository", { repository: "acme/other" }, /repository .* !=/],
]) {
  test(`verify refuses a tuple for ${name}`, () => assert.throws(() => verify(tuple(), expected), msg));
}

const info = (flags) => `/b: go1.27.4\n\tpath\tgithub.com/multica-ai/multica/server/cmd/multica\n\tbuild\t-ldflags="-s -w ${flags}"\n\tbuild\tCGO_ENABLED=0\n`;
const cliFlags = `-X main.version=${VER} -X main.commit=${SHA.slice(0, 7)} -X main.buildCommit=${SHA} -X main.date=2026-12-20`;

test("ldflag reads the linker flags the build used, not other text", () => {
  assert.equal(ldflag(info(cliFlags), "buildCommit"), SHA);
  assert.equal(ldflag(info(cliFlags), "commit"), SHA.slice(0, 7));
  assert.equal(ldflag(info("-X main.commit=unknown"), "commit"), "unknown");
  assert.equal(ldflag(`decoy -X main.commit=${SHA}\n${info("")}`, "commit"), "");
  assert.equal(ldflag("not go version -m output", "commit"), "");
});

function evidenceFixture({ serverFlags = `-X main.version=${VER} -X main.commit=${SHA}`, serverBytes = `main.commit=${SHA} ${VER}`, flags = cliFlags, cliBytes = `${SHA} ${SHA.slice(0, 7)} ${VER}`, version = VER } = {}) {
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-"));
  const file = (name, body) => (writeFileSync(join(dir, name), body), join(dir, name));
  return childEnv({
    GITHUB_REPOSITORY: "acme/fork",
    GITHUB_EVENT_NAME: "push",
    TARGET_SHA: SHA,
    BUILD_VERSION: version,
    CLI_PATH: file("multica-linux-amd64", `\0binary ${cliBytes}\0`),
    CLI_BUILDINFO: file("cli.buildinfo", info(flags)),
    SERVER_PATH: file("server", `\0binary ${serverBytes}\0`),
    SERVER_BUILDINFO: file("server.buildinfo", info(serverFlags)),
    EVIDENCE_PATH: join(dir, "evidence.json"),
    BACKEND_IMAGE: "ghcr.io/acme/fork-backend",
    BACKEND_DIGEST: D1,
    BACKEND_REVISION: SHA,
    BACKEND_VERSION: VER,
    WEB_IMAGE: "ghcr.io/acme/fork-web",
    WEB_DIGEST: D2,
    WEB_REVISION: SHA,
    WEB_VERSION: VER,
  });
}
const run = (args, env) => spawnSync(process.execPath, [SCRIPT, ...args], { env, encoding: "utf8" });

test("evidence command records digests, linked commits and the CLI checksum", () => {
  const env = evidenceFixture();
  execFileSync(process.execPath, [SCRIPT, "evidence"], { env });
  const ev = JSON.parse(readFileSync(env.EVIDENCE_PATH, "utf8"));
  assert.equal(ev.cli.sha256, execFileSync("sha256sum", [env.CLI_PATH]).toString().split(" ")[0]);
  assert.equal(ev.cli.size, readFileSync(env.CLI_PATH).length);
  assert.equal(ev.images.backend.embedded_commit, SHA);
  assert.equal(ev.cli.build_commit, SHA);
  assert.equal(ev.cli.commit, SHA.slice(0, 7));
  assert.equal(ev.version, VER);
  assert.equal(ev.cli.version, VER);
  assert.equal(ev.images.backend.embedded_version, VER);
  assert.equal(ev.images.web.version, VER);
  assert.equal(run(["verify", env.EVIDENCE_PATH], env).status, 0);
});

for (const [name, over, msg] of [
  ["server linked with unknown but carrying the SHA elsewhere", { serverFlags: "-X main.commit=unknown" }, /server main.commit is not linked/],
  ["server flags claim the SHA the binary lacks", { serverBytes: "main.commit=unknown" }, /server main.commit is not linked/],
  ["CLI linked with unknown buildCommit and a decoy SHA", { flags: `-X main.commit=${SHA.slice(0, 7)} -X main.buildCommit=unknown` }, /cli main.buildCommit is not linked/],
  ["CLI linked with unknown commit and a decoy SHA", { flags: `-X main.commit=unknown -X main.buildCommit=${SHA}` }, /cli main.commit is not linked/],
  ["CLI linked with a git describe version", { flags: cliFlags.replace(VER, "v0.17.0-20-geeadfcbe39") }, /cli main.version is not linked/],
  ["server flags claim the version the binary lacks", { serverBytes: `main.commit=${SHA}` }, /server main.version is not linked/],
  ["a static fork version for every artifact", { version: "v0.17.0-fork" }, /version v0.17.0-fork is not/],
  ["CLI built from another commit", { flags: cliFlags.replaceAll(SHA, PIN).replace(SHA.slice(0, 7), PIN.slice(0, 7)) }, /cli main.buildCommit/],
]) {
  test(`evidence refuses decoy: ${name}`, () => {
    const red = run(["evidence"], evidenceFixture(over));
    assert.equal(red.status, 1);
    assert.match(red.stderr, msg);
  });
}

test("verify with a CLI path refuses a CLI that changed after the receipt", () => {
  const env = evidenceFixture();
  execFileSync(process.execPath, [SCRIPT, "evidence"], { env });
  assert.equal(run(["verify", env.EVIDENCE_PATH], env).status, 0);
  writeFileSync(env.CLI_PATH, `${readFileSync(env.CLI_PATH)}tampered`);
  const red = run(["verify", env.EVIDENCE_PATH], env);
  assert.equal(red.status, 1);
  assert.match(red.stderr, /CLI file does not match the receipt/);
  writeFileSync(env.CLI_PATH, "x".repeat(JSON.parse(readFileSync(env.EVIDENCE_PATH, "utf8")).cli.size));
  assert.match(run(["verify", env.EVIDENCE_PATH], env).stderr, /CLI file does not match the receipt/);
});

test("stamp names a fork build by its release tag and commit time in ICT", () => {
  assert.equal(stamp("v0.17.0", "2026-12-20T23:35:59+07:00"), VER);
  assert.equal(stamp("v0.17.0", "2026-12-20T16:35:00Z"), VER);
  assert.equal(stamp("0.17.0", "2026-12-20T16:35:00Z"), VER);
  assert.equal(stamp("v0.17.0", "2026-12-20T17:00:00Z"), "0.17.0-20261221-0000", "the day rolls over at ICT midnight");
  assert.equal(stamp("v0.17.0", "2026-12-20T09:05:00-08:00"), "0.17.0-20261221-0005");
});

test("stamped versions sort by commit time", () => {
  const times = ["2026-12-21T00:01:00+07:00", "2026-12-20T16:35:00Z", "2026-12-20T09:00:00-08:00", "2027-01-02T03:04:00Z", "2026-12-09T23:59:00+07:00"];
  const byTime = [...times].sort((a, b) => Date.parse(a) - Date.parse(b)).map((t) => stamp("v0.17.0", t));
  assert.deepEqual([...byTime].sort(), byTime);
});

for (const [name, tag, date, msg] of [
  ["a static fork tag", "v0.17.0-fork", "2026-12-20T16:35:00Z", /release tag v0.17.0-fork is not vX.Y.Z/],
  ["a release candidate tag", "v0.17.0-rc1", "2026-12-20T16:35:00Z", /release tag/],
  ["no tag", "", "2026-12-20T16:35:00Z", /release tag/],
  ["no commit date", "v0.17.0", "", /commit date .* is not an ISO 8601 time/],
  ["a date without a time zone", "v0.17.0", "2026-12-20T23:35:00", /commit date/],
  ["a date that is not a time", "v0.17.0", "yesterday", /commit date/],
]) {
  test(`stamp refuses ${name}`, () => assert.throws(() => stamp(tag, date), msg));
}

test("stamp command prints the version from TAG and COMMIT_DATE", () => {
  const green = run(["stamp"], childEnv({ TAG: "v0.17.0", COMMIT_DATE: "2026-12-20T23:35:12+07:00" }));
  assert.equal(green.status, 0, green.stderr);
  assert.equal(green.stdout, `${VER}\n`);
  const red = run(["stamp"], childEnv({ TAG: "v0.17.0-fork", COMMIT_DATE: "2026-12-20T23:35:12+07:00" }));
  assert.equal(red.status, 1);
  assert.equal(red.stdout, "");
});

const REF = `ghcr.io/acme/fork-web:sha-${SHA}`;
const docker = (status, stdout = "", stderr = "", error) => () => ({ status, stdout, stderr, error });
test("probe returns the registry digest of a present tag and empty only for a confirmed absence", () => {
  assert.equal(probe(REF, docker(0, JSON.stringify({ digest: D1 }))), D1);
  assert.equal(probe(REF, docker(1, "", `ERROR: ${REF}: not found\n`)), "");
  assert.equal(probe(REF, docker(1, "", `#1 resolving\nERROR: ${REF}: not found`)), "");
});

for (const [name, result, msg] of [
  ["registry timeout", docker(1, "", "ERROR: failed to do request: Head: dial tcp: i/o timeout"), /failed/],
  ["deadline exceeded", docker(1, "", "ERROR: context deadline exceeded"), /failed/],
  ["auth denial", docker(1, "", "ERROR: denied: permission_denied: read_package"), /failed/],
  ["not found wrapped in a 503", docker(1, "", "ERROR: unexpected status 503: not found upstream"), /failed/],
  ["rate limit", docker(1, "", "ERROR: toomanyrequests: too many requests"), /failed/],
  ["unknown failure", docker(1, "", "ERROR: something else"), /failed/],
  ["a missing Docker context", docker(1, "", 'ERROR: context "builder" not found'), /failed/],
  ["a missing builder", docker(1, "", 'ERROR: no builder "cd-qualify-1-1" found'), /failed/],
  ["another ref that is not found", docker(1, "", "ERROR: ghcr.io/acme/fork-web:sha-other: not found"), /failed/],
  ["a bare manifest unknown", docker(1, "", "ERROR: manifest unknown"), /failed/],
  ["the ref named inside another not-found error", docker(1, "", `ERROR: failed to copy ${REF}: config not found`), /failed/],
  ["docker missing", docker(null, "", "", new Error("spawn docker ENOENT")), /ENOENT/],
  ["killed by the probe timeout", docker(null, "", "", new Error("spawnSync docker ETIMEDOUT")), /ETIMEDOUT/],
  ["a tag answer without a digest", docker(0, JSON.stringify({ digest: "latest" })), /returned digest latest/],
]) {
  test(`probe never treats ${name} as absent`, () => assert.throws(() => probe(REF, result), msg));
}

const api = (status, body) => async (url, opts) => {
  api.last = { url, opts };
  return { ok: status >= 200 && status < 300, status, json: async () => body };
};
const lookup = { GITHUB_API_URL: "https://api.example", GITHUB_REPOSITORY: "acme/fork", TARGET_SHA: SHA, GH_TOKEN: "t" };
test("completed finds an unexpired tuple for the target and ignores expired ones", async () => {
  assert.equal(await completed(lookup, api(200, { artifacts: [{ id: 9, expired: false, workflow_run: { id: 77 } }] })), "77");
  assert.match(api.last.url, new RegExp(`name=cd-qualification-${SHA}$`));
  assert.equal(api.last.opts.headers.authorization, "Bearer t");
  assert.equal(await completed(lookup, api(200, { artifacts: [{ id: 9, expired: true, workflow_run: { id: 77 } }] })), "");
  assert.equal(await completed(lookup, api(200, { artifacts: [] })), "");
});

test("completed fails closed when the artifact lookup fails", async () => {
  await assert.rejects(completed(lookup, api(403, {})), /artifact lookup failed with HTTP 403/);
  await assert.rejects(completed(lookup, api(502, {})), /HTTP 502/);
});

test("gate command fails closed with workflow errors and writes no output", () => {
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-"));
  const out = join(dir, "out");
  writeFileSync(out, "");
  const env = childEnv({ ...push({ GITHUB_REF: "refs/pull/1/merge" }), GITHUB_OUTPUT: out });
  const red = spawnSync(process.execPath, [SCRIPT, "gate"], { env, encoding: "utf8" });
  assert.equal(red.status, 1);
  assert.match(red.stderr, /::error::untrusted ref/);
  assert.equal(readFileSync(out, "utf8"), "");

  execFileSync(process.execPath, [SCRIPT, "gate"], { env: childEnv({ ...push(), GITHUB_OUTPUT: out }) });
  assert.equal(readFileSync(out, "utf8"), `sha=${SHA}\nbackend=fork-backend\nweb=fork-web\n`);
});

test("commands still run when the script is reached through a symlinked directory", () => {
  // A self-hosted runner's work directory can sit behind a symlink; the gate must never be skipped.
  const link = join(mkdtempSync(join(tmpdir(), "cd-qualify-link-")), "tools");
  symlinkSync(fileURLToPath(new URL(".", import.meta.url)), link);
  const viaLink = (args, env) => spawnSync(process.execPath, [join(link, "cd-qualify.mjs"), ...args], { env, encoding: "utf8" });
  const red = viaLink(["gate"], childEnv({}));
  assert.equal(red.status, 1);
  assert.match(red.stderr, /qualification is off/);
  assert.equal(viaLink(["stamp"], childEnv({ TAG: "v0.17.0", COMMIT_DATE: "2026-12-20T23:35:12+07:00" })).stdout, `${VER}\n`);
});

test("subprocess fixtures ignore the runner's own GitHub and qualification variables", () => {
  const hostile = { PATH: process.env.PATH, GITHUB_TRIGGERING_ACTOR: "re-run-bot[bot]", GITHUB_REF_PROTECTED: "false", ALLOWED_RUNNERS: "x", CLI_PATH: "/nope" };
  const env = childEnv(push(), hostile);
  assert.equal(env.GITHUB_TRIGGERING_ACTOR, "owner");
  assert.equal(env.GITHUB_REF_PROTECTED, "true");
  assert.equal(env.ALLOWED_RUNNERS, undefined);
  assert.equal(env.CLI_PATH, undefined);
  assert.equal(run(["gate"], env).status, 0);
  assert.match(run(["gate"], childEnv(push({ GITHUB_TRIGGERING_ACTOR: "intruder" }), hostile)).stderr, /actor intruder may not rerun/);
});

const repoFile = (path) => fileURLToPath(new URL(`../${path}`, import.meta.url));
test("ldflag reads real `go version -m` metadata from a released CLI", () => {
  const info = readFileSync(new URL("./fixtures/cd-qualify/multica-c0409c266.buildinfo", import.meta.url), "utf8");
  assert.equal(ldflag(info, "buildCommit"), "c0409c2666eeb36b8f8cad3ff52a5b09aa55f31b");
  assert.equal(ldflag(info, "commit"), "c0409c266");
  // Go records -ldflags only without -trimpath (golang/go#52372); a trimpath build has no value to verify.
  const trimmed = info.replace(/^\tbuild\t-ldflags=.*\n/m, "\tbuild\t-trimpath=true\n");
  assert.equal(ldflag(trimmed, "buildCommit"), "");
});

test("the CLI build records the linker flags that verification reads", () => {
  const build = readFileSync(repoFile("deploy/cd/cli.Dockerfile"), "utf8").match(/go build[\s\S]*?-o \/out\/multica/)[0];
  assert.doesNotMatch(build, /-trimpath/, "-trimpath makes Go omit -ldflags from the build metadata");
  for (const field of ["version", "commit", "buildCommit", "date"]) assert.match(build, new RegExp(`-X main\\.${field}=`));
});

const WORKFLOW = repoFile(".github/workflows/cd-qualification.yml");
const workflowSkip = !existsSync(WORKFLOW) && "workflow patch not applied";
test("the workflow admits only protected main before scheduling on a build runner", { skip: workflowSkip }, () => {
  const wf = readFileSync(WORKFLOW, "utf8");
  const admit = wf.match(/^  build:\n    if: \$\{\{ (.*) \}\}\n    runs-on: \[self-hosted/m)?.[1] ?? "";
  for (const term of ["vars.CD_QUALIFY_REPOSITORY == github.repository", "github.ref == 'refs/heads/main'", "github.ref_protected"]) {
    assert.ok(admit.split(" && ").includes(term), `job admission lacks ${term}`);
  }
  assert.ok(wf.indexOf("uses: actions/setup-node@") < wf.indexOf("cd-qualify.mjs gate"), "pinned Node setup must precede the gate");
});

test("the workflow stamps every artifact with one sortable fork version", { skip: workflowSkip }, () => {
  const wf = readFileSync(WORKFLOW, "utf8");
  assert.match(wf, /version="\$\(TAG="\$tag" COMMIT_DATE="\$date" node tools\/scripts\/cd-qualify\.mjs stamp\)"/);
  assert.doesNotMatch(wf, /--abbrev=10|-fork\b/, "no git describe or static fork version");
  for (const use of ['"VERSION=${BUILD_VERSION}"', '"NEXT_PUBLIC_APP_VERSION=${BUILD_VERSION}"', '"org.opencontainers.image.version=${BUILD_VERSION}"']) {
    assert.ok(wf.includes(use), `workflow lacks ${use}`);
  }
  assert.equal(wf.match(/"VERSION=\$\{BUILD_VERSION\}"/g).length, 2, "server and CLI builds both take BUILD_VERSION");
});

test("every action the workflow uses is pinned in actions.lock", { skip: workflowSkip }, () => {
  const lock = readFileSync(repoFile(".github/workflows/actions.lock"), "utf8").split("\n    '.github/workflows/cd-qualification.yml':\n")[1]?.split(/\n    '/)[0] ?? "";
  const pinned = [...lock.matchAll(/- '([^']+)'/g)].map((m) => m[1]).sort();
  const used = [...new Set([...readFileSync(WORKFLOW, "utf8").matchAll(/uses: (\S+)/g)].map((m) => m[1]))].sort();
  assert.deepEqual(used, pinned);
});
