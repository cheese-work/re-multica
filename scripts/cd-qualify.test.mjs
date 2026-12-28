import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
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

const slot = (over = {}) => ({
  GITHUB_REPOSITORY: "acme/fork",
  TRUSTED_REPOSITORY: "acme/fork",
  GITHUB_REF: "refs/heads/main",
  GITHUB_REF_PROTECTED: "true",
  GITHUB_EVENT_NAME: "schedule",
  GITHUB_SHA: "f".repeat(40),
  DISPATCH_SHA: SHA,
  GITHUB_ACTOR: "owner",
  GITHUB_TRIGGERING_ACTOR: "owner",
  GITHUB_RUN_ATTEMPT: "1",
  RUNNER_LABEL: "builder-1",
  ...over,
});
const dispatch = (over = {}) =>
  slot({ GITHUB_EVENT_NAME: "workflow_dispatch", DISPATCH_SHA: PIN, ALLOWED_ACTORS: "owner, ops", ...over });

const goodHost = {
  RUNNER_NAME: "builder-07",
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

test("a deployment slot qualifies the commit it chose into this repository's packages", () => {
  assert.equal(gate(slot({ GITHUB_EVENT_NAME: "workflow_run", GITHUB_ACTOR: "agent" })).sha, SHA);
  assert.deepEqual(gate(slot()), { sha: SHA, backend: "fork-backend", web: "fork-web" });
});

test("a manual run from main by a listed actor qualifies the commit it names", () => {
  assert.equal(gate(dispatch()).sha, PIN);
});

for (const [name, env, msg] of [
  ["unconfigured repository is off", slot({ TRUSTED_REPOSITORY: "" }), /qualification is off/],
  ["fork repository", slot({ GITHUB_REPOSITORY: "evil/fork" }), /untrusted repository/],
  ["branch ref", slot({ GITHUB_REF: "refs/heads/feature" }), /untrusted ref/],
  ["tag ref", slot({ GITHUB_REF: "refs/tags/v1.0.0" }), /untrusted ref/],
  ["push event", slot({ GITHUB_EVENT_NAME: "push" }), /untrusted event/],
  ["pull request event", slot({ GITHUB_EVENT_NAME: "pull_request" }), /untrusted event/],
  ["pull_request_target event", slot({ GITHUB_EVENT_NAME: "pull_request_target" }), /untrusted event/],
  ["missing runner label", slot({ RUNNER_LABEL: "" }), /host-specific runner label/],
  ["generic runner label", slot({ RUNNER_LABEL: "self-hosted" }), /host-specific runner label/],
  ["label with spaces", slot({ RUNNER_LABEL: "a b" }), /host-specific runner label/],
  ["short slot SHA", slot({ DISPATCH_SHA: "eeadfcbe" }), /not a full lowercase commit SHA/],
  ["repository named like the release images", slot({ GITHUB_REPOSITORY: "acme/multica", TRUSTED_REPOSITORY: "acme/multica" }), /overwrite a release image/],
  ["manual run of a branch name", dispatch({ DISPATCH_SHA: "main" }), /not a full lowercase commit SHA/],
  ["manual run of a short SHA", dispatch({ DISPATCH_SHA: "aaaa" }), /not a full lowercase commit SHA/],
  ["manual run from a branch", dispatch({ GITHUB_REF: "refs/heads/other" }), /untrusted ref/],
  ["manual run by another actor", dispatch({ GITHUB_ACTOR: "bot" }), /may not start or rerun a manual run/],
  ["manual run with no allowed actors", dispatch({ ALLOWED_ACTORS: "" }), /may not start or rerun a manual run/],
  ["unprotected main", slot({ GITHUB_REF_PROTECTED: "false" }), /main is not protected/],
  ["main without protection data", slot({ GITHUB_REF_PROTECTED: undefined }), /main is not protected/],
  ["manual rerun by an unlisted initiator", dispatch({ GITHUB_TRIGGERING_ACTOR: "intruder" }), /actor intruder may not start or rerun/],
  ["slot rerun by an unlisted initiator", slot({ GITHUB_TRIGGERING_ACTOR: "intruder", GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "owner" }), /actor intruder may not rerun/],
  ["unlisted slot actor rerunning their own run", slot({ GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "ops" }), /actor owner may not rerun/],
  ["unlisted slot actor on a later attempt", slot({ GITHUB_RUN_ATTEMPT: "7", ALLOWED_ACTORS: "" }), /actor owner may not rerun/],
  ["missing run attempt", slot({ GITHUB_RUN_ATTEMPT: undefined }), /run attempt/],
  ["malformed run attempt", slot({ GITHUB_RUN_ATTEMPT: "0" }), /run attempt/],
]) {
  test(`gate refuses: ${name}`, () => assert.throws(() => gate(env), msg));
}

test("host accepts a self-hosted Linux amd64 runner with an amd64 Docker engine", () => {
  assert.doesNotThrow(() => host(goodHost));
});

test("push rerun by a listed actor and a manual rerun by a listed initiator still qualify", () => {
  assert.equal(gate(slot({ GITHUB_TRIGGERING_ACTOR: "ops", GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "ops" })).sha, SHA);
  assert.equal(gate(slot({ GITHUB_RUN_ATTEMPT: "2", ALLOWED_ACTORS: "owner" })).sha, SHA);
  assert.equal(gate(slot({ ALLOWED_ACTORS: "" })).sha, SHA, "a first push attempt needs no listed actor");
  assert.equal(gate(dispatch({ GITHUB_TRIGGERING_ACTOR: "ops" })).sha, PIN);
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

test("stamp names a fork build by its tracked release and commit time in ICT", () => {
  assert.equal(stamp("0.17.0", "2026-12-20T23:35:59+07:00"), VER);
  assert.equal(stamp("0.17.0", "2026-12-20T16:35:00Z"), VER);
  assert.equal(stamp("0.17.0", "2026-12-20T17:00:00Z"), "0.17.0-20261221-0000", "the day rolls over at ICT midnight");
  assert.equal(stamp("0.17.0", "2026-12-20T09:05:00-08:00"), "0.17.0-20261221-0005");
});

test("stamped versions sort by commit time", () => {
  const times = ["2026-12-21T00:01:00+07:00", "2026-12-20T16:35:00Z", "2026-12-20T09:00:00-08:00", "2027-01-02T03:04:00Z", "2026-12-09T23:59:00+07:00"];
  const byTime = [...times].sort((a, b) => Date.parse(a) - Date.parse(b)).map((t) => stamp("0.17.0", t));
  assert.deepEqual([...byTime].sort(), byTime);
});

for (const [name, tag, date, msg] of [
  ["a static fork release", "0.17.0-fork", "2026-12-20T16:35:00Z", /release 0.17.0-fork is not X.Y.Z/],
  ["a tag-shaped release", "v0.17.0", "2026-12-20T16:35:00Z", /release v0.17.0 is not X.Y.Z/],
  ["a release candidate", "0.17.0-rc1", "2026-12-20T16:35:00Z", /release/],
  ["no release", undefined, "2026-12-20T16:35:00Z", /release undefined/],
  ["no commit date", "0.17.0", "", /commit date .* is not an ISO 8601 time/],
  ["a date without a time zone", "0.17.0", "2026-12-20T23:35:00", /commit date/],
  ["a date that is not a time", "0.17.0", "yesterday", /commit date/],
]) {
  test(`stamp refuses ${name}`, () => assert.throws(() => stamp(tag, date), msg));
}

const pkg = (version) => {
  const file = join(mkdtempSync(join(tmpdir(), "cd-qualify-pkg-")), "package.json");
  writeFileSync(file, JSON.stringify({ name: "web", version }));
  return file;
};
test("stamp command prints the version from a package.json release and COMMIT_DATE", () => {
  const green = run(["stamp", pkg("0.17.0")], childEnv({ COMMIT_DATE: "2026-12-20T23:35:12+07:00" }));
  assert.equal(green.status, 0, green.stderr);
  assert.equal(green.stdout, `${VER}\n`);
  for (const version of ["0.17.0-fork", "v0.17.0", undefined]) {
    const red = run(["stamp", pkg(version)], childEnv({ COMMIT_DATE: "2026-12-20T23:35:12+07:00" }));
    assert.equal(red.status, 1, `release ${version} must be refused`);
    assert.equal(red.stdout, "");
  }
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
// The artifact listing, then each producing run by id with its conclusion.
const records = (artifacts, conclusions = {}) => async (url, opts) => {
  const id = url.match(/\/actions\/runs\/(\d+)$/)?.[1];
  if (!id) return api(200, { artifacts })(url, opts);
  return api(id in conclusions ? 200 : 502, { conclusion: conclusions[id] })(url, opts);
};
const record = (run, expired = false) => ({ id: run + 1000, expired, workflow_run: { id: run } });
test("completed finds an unexpired tuple from a successful run and ignores expired ones", async () => {
  assert.equal(await completed(lookup, records([record(77)], { 77: "success" })), "77");
  assert.match(api.last.url, /\/repos\/acme\/fork\/actions\/runs\/77$/);
  assert.equal(api.last.opts.headers.authorization, "Bearer t");
  assert.equal(await completed(lookup, records([record(77, true)], { 77: "success" })), "");
  assert.equal(await completed(lookup, records([])), "");
});

test("a record uploaded by a run that did not succeed does not block a retry", async () => {
  for (const conclusion of ["cancelled", "failure", null]) assert.equal(await completed(lookup, records([record(77)], { 77: conclusion })), "", `${conclusion}`);
  // Once the retry succeeds, its record counts wherever it is listed.
  assert.equal(await completed(lookup, records([record(77), record(78)], { 77: "cancelled", 78: "success" })), "78");
});

test("completed fails closed when the artifact or run lookup fails", async () => {
  await assert.rejects(completed(lookup, api(403, {})), /artifact lookup failed with HTTP 403/);
  await assert.rejects(completed(lookup, api(502, {})), /HTTP 502/);
  await assert.rejects(completed(lookup, records([record(77)])), /run lookup failed with HTTP 502/);
});

test("the upload replaces the record a cancelled attempt of the same run left behind", { skip: !existsSync(new URL("../.github/workflows/cd-qualification.yml", import.meta.url)) }, () => {
  const wf = readFileSync(new URL("../.github/workflows/cd-qualification.yml", import.meta.url), "utf8");
  assert.match(wf, /uses: actions\/upload-artifact@\S+\n {8}with:\n(?: {10}.*\n)*? {10}overwrite: true\n/);
});

test("gate command fails closed with workflow errors and writes no output", () => {
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-"));
  const out = join(dir, "out");
  writeFileSync(out, "");
  const env = childEnv({ ...slot({ GITHUB_REF: "refs/pull/1/merge" }), GITHUB_OUTPUT: out });
  const red = spawnSync(process.execPath, [SCRIPT, "gate"], { env, encoding: "utf8" });
  assert.equal(red.status, 1);
  assert.match(red.stderr, /::error::untrusted ref/);
  assert.equal(readFileSync(out, "utf8"), "");

  execFileSync(process.execPath, [SCRIPT, "gate"], { env: childEnv({ ...slot(), GITHUB_OUTPUT: out }) });
  assert.equal(readFileSync(out, "utf8"), `sha=${SHA}\nbackend=fork-backend\nweb=fork-web\n`);
});

for (const [mode, flags] of [["by default", []], ["with --preserve-symlinks-main", ["--preserve-symlinks-main"]]]) {
  test(`commands still run through a symlinked directory ${mode}`, () => {
    // A self-hosted runner's work directory can sit behind a symlink; the gate must never be skipped.
    const link = join(mkdtempSync(join(tmpdir(), "cd-qualify-link-")), "tools");
    symlinkSync(fileURLToPath(new URL(".", import.meta.url)), link);
    const viaLink = (args, env) => spawnSync(process.execPath, [...flags, join(link, "cd-qualify.mjs"), ...args], { env, encoding: "utf8" });
    const red = viaLink(["gate"], childEnv({}));
    assert.equal(red.status, 1, "a disabled gate must exit 1");
    assert.match(red.stderr, /qualification is off/);
    assert.equal(viaLink(["stamp", pkg("0.17.0")], childEnv({ COMMIT_DATE: "2026-12-20T23:35:12+07:00" })).stdout, `${VER}\n`);
    const viaOptions = spawnSync(process.execPath, [join(link, "cd-qualify.mjs"), "gate"], { env: childEnv({ NODE_OPTIONS: flags.join(" ") }), encoding: "utf8" });
    assert.equal(viaOptions.status, 1, "a disabled gate must exit 1 when NODE_OPTIONS sets the mode");
  });
}

test("subprocess fixtures ignore the runner's own GitHub and qualification variables", () => {
  const hostile = { PATH: process.env.PATH, GITHUB_TRIGGERING_ACTOR: "re-run-bot[bot]", GITHUB_REF_PROTECTED: "false", CLI_PATH: "/nope" };
  const env = childEnv(slot(), hostile);
  assert.equal(env.GITHUB_TRIGGERING_ACTOR, "owner");
  assert.equal(env.GITHUB_REF_PROTECTED, "true");
  assert.equal(env.CLI_PATH, undefined);
  assert.equal(run(["gate"], env).status, 0);
  assert.match(run(["gate"], childEnv(slot({ GITHUB_TRIGGERING_ACTOR: "intruder", GITHUB_RUN_ATTEMPT: "2" }), hostile)).stderr, /actor intruder may not rerun/);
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

const dockerfile = (name) => readFileSync(repoFile(name), "utf8");
test("the server image compiles the CLI once with the linker flags that verification reads", () => {
  const build = dockerfile("Dockerfile");
  const cli = build.match(/go build [^\n]*(?:\\\n[^\n]*)*?\.\/cmd\/multica\b/)?.[0] ?? "";
  assert.doesNotMatch(cli, /-trimpath/, "-trimpath makes Go omit -ldflags from the build metadata");
  assert.match(cli, /-X main\.version=\$\{VERSION\}/);
  assert.match(cli, /-X main\.commit=\$\{short\}/, "the CLI carries the short commit");
  assert.match(cli, /-X main\.buildCommit=\$\{COMMIT\}/);
  assert.match(cli, /-X main\.date=/);
  assert.equal(build.match(/\.\/cmd\/multica\b/g).length, 1, "one compile of the CLI");
  assert.doesNotMatch(dockerfile("deploy/cd/cli.Dockerfile"), /go build|go mod/, "the CLI is extracted, not compiled again");
  assert.match(dockerfile("deploy/cd/cli.Dockerfile"), /COPY --from=server \/app\/multica \/app\/server /);
});

test("dependency and compiler caches are BuildKit cache mounts", () => {
  for (const [file, targets] of [["Dockerfile", ["/go/pkg/mod", "/root/.cache/go-build"]], ["Dockerfile.web", ["/pnpm/store", "/app/apps/web/.next/cache"]]]) {
    for (const target of targets) assert.ok(dockerfile(file).includes(`--mount=type=cache,target=${target}`), `${file} lacks a cache mount for ${target}`);
  }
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

test("server VERSION, web NEXT_PUBLIC_APP_VERSION and CLI VERSION are one stamped value", { skip: workflowSkip }, () => {
  const wf = readFileSync(WORKFLOW, "utf8");
  const values = [...wf.matchAll(/--build-arg "(VERSION|NEXT_PUBLIC_APP_VERSION)=([^"]*)"/g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(values.map(([k]) => k).sort(), ["NEXT_PUBLIC_APP_VERSION", "VERSION"], "server and web builds each take a version; the CLI comes from the server image");
  assert.deepEqual([...new Set(values.map(([, v]) => v))], ["${BUILD_VERSION}"], "both take the same stamped value");
  assert.deepEqual([...wf.matchAll(/BUILD_VERSION=([^"\s]*)/g)].map((m) => m[1]), ["${version}"], "BUILD_VERSION is set once, from the stamp");
  assert.ok(wf.includes('"org.opencontainers.image.version=${BUILD_VERSION}"'), "images carry the version label");
  assert.doesNotMatch(wf, /git[^\n]*describe|v?\d+\.\d+\.\d+-fork/, "no tag lookup or static fork version");
});

// Replays the workflow's stamp lines against a target whose only tag is a fork tag.
function replayStampStep(release) {
  const step = readFileSync(WORKFLOW, "utf8").match(/^ *# Fork version[^\n]*\n(?:.*\n)*? *version="\$\(.*\n/m)?.[0];
  assert.ok(step, "workflow lacks the stamp lines");
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-step-"));
  const src = join(dir, "src", "apps", "web");
  execFileSync("mkdir", ["-p", src]);
  writeFileSync(join(src, "package.json"), JSON.stringify({ name: "web", version: release }));
  const env = childEnv({ GIT_COMMITTER_DATE: "2026-12-20T16:35:34+07:00", GIT_AUTHOR_DATE: "2026-12-20T16:35:34+07:00" });
  const git = (...args) => execFileSync("git", ["-C", join(dir, "src"), ...args], { encoding: "utf8", env }).trim();
  git("init", "-q");
  git("add", ".");
  git("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture");
  git("tag", `rc193-${git("rev-parse", "--short", "HEAD")}`);
  assert.equal(git("tag", "--list", "v*"), "", "the fixture has no release tags");
  symlinkSync(fileURLToPath(new URL("..", import.meta.url)), join(dir, "tools"), "dir");
  return spawnSync("bash", ["-euo", "pipefail", "-c", `${step}printf %s "$version"`], { cwd: dir, encoding: "utf8", env: childEnv({ TARGET_SHA: git("rev-parse", "HEAD") }) });
}

test("the stamp step versions a target that has no release tags", { skip: workflowSkip }, () => {
  const green = replayStampStep("0.17.0");
  assert.equal(green.status, 0, green.stderr);
  assert.equal(green.stdout, "0.17.0-20261220-1635");
});

test("the stamp step fails on an untracked release", { skip: workflowSkip }, () => {
  const red = replayStampStep("0.17.0-fork");
  assert.notEqual(red.status, 0);
  assert.equal(red.stdout, "");
  assert.match(red.stderr, /release 0.17.0-fork is not X.Y.Z/);
});

// The image bakes the daemon release mirror only when it is told its source. Without this argument a
// deploy silently serves no daemon builds and every machine stays on its old one.
test("the workflow gives the server image its daemon release source", { skip: workflowSkip }, () => {
  assert.match(readFileSync(WORKFLOW, "utf8"), /--build-arg "DAEMON_RELEASE_SOURCE=\$\{GITHUB_REPOSITORY\}"/);
});

// The deployed web image is built here, so a missing step leaves /changelog without the fork's changes.
test("the workflow writes the fork changelog before it builds the web image", { skip: workflowSkip }, () => {
  const wf = readFileSync(WORKFLOW, "utf8");
  const fetch = wf.indexOf("fork-changelog-fetch.mjs --sha");
  assert.ok(fetch !== -1 && fetch < wf.indexOf("publish web "), "workflow does not write entries.json before the web build");
  assert.match(wf, /--out apps\/web\/\.fork-changelog\/entries\.json/);
});

test("every action the workflow uses is pinned in actions.lock", { skip: workflowSkip }, () => {
  const lock = readFileSync(repoFile(".github/workflows/actions.lock"), "utf8").split("\n    '.github/workflows/cd-qualification.yml':\n")[1]?.split(/\n    '/)[0] ?? "";
  const pinned = [...lock.matchAll(/- '([^']+)'/g)].map((m) => m[1]).sort();
  const used = [...new Set([...readFileSync(WORKFLOW, "utf8").matchAll(/uses: (\S+)/g)].map((m) => m[1]))].sort();
  assert.deepEqual(used, pinned);
});

function extractWorkflowBlock(startPattern, endPattern) {
  const wf = readFileSync(WORKFLOW, "utf8");
  const start = wf.search(startPattern);
  assert.notEqual(start, -1, `workflow lacks ${startPattern}`);
  const tail = wf.slice(start);
  const end = endPattern ? tail.search(endPattern) : -1;
  return (end === -1 ? tail : tail.slice(0, end)).trim();
}

function replayBuilderAndCleanup({ dockerEnv = {}, failBuildxCreate = false } = {}) {
  const setupStep = extractWorkflowBlock(/^ *export DOCKER_CONFIG="\$RUNNER_TEMP\/docker-config"/m, /\n\n      - name: Build or reuse/);
  const cleanupStep = extractWorkflowBlock(/^ *if \[ -d "\$DOCKER_CONFIG" \]; then$/m, /\n *# Private job files/);
  const removeFiles = extractWorkflowBlock(/^ *run: rm -rf "\$RUNNER_TEMP\/docker-config"/m, null)
    .replace(/^run: /, "");
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-builder-"));
  const bin = join(dir, "bin");
  const runnerTemp = join(dir, "runner-temp");
  const home = join(dir, "home");
  const logFile = join(dir, "docker.log");
  mkdirSync(bin, { recursive: true });
  mkdirSync(runnerTemp, { recursive: true });
  mkdirSync(home, { recursive: true });
  const stub = join(bin, "docker");
  writeFileSync(
    stub,
    `#!/usr/bin/env bash
printf '%s|%s\\n' "\${DOCKER_CONFIG:-}" "$*" >> ${JSON.stringify(logFile)}
if [ "\${FAIL_BUILDX_CREATE:-0}" = "1" ] && [ "\${1:-}" = "buildx" ] && [ "\${2:-}" = "create" ]; then
  exit 1
fi
exit 0
`,
  );
  chmodSync(stub, 0o755);
  const baseEnv = Object.fromEntries(
    Object.entries(childEnv({})).filter(([k]) => !/^DOCKER_(HOST|TLS_VERIFY|CERT_PATH|CONFIG)$/.test(k)),
  );
  const env = {
    ...baseEnv,
    PATH: `${bin}:${baseEnv.PATH ?? "/usr/bin:/bin"}`,
    HOME: home,
    RUNNER_TEMP: runnerTemp,
    RUNNER_NAME: "42-1",
    BUILDER: "cd-qualify-42-1",
    GITHUB_ENV: join(dir, "github-env"),
    GH_TOKEN: "test-token",
    GITHUB_ACTOR: "owner",
    FAIL_BUILDX_CREATE: failBuildxCreate ? "1" : "0",
    ...dockerEnv,
  };
  const setup = spawnSync("bash", ["-euo", "pipefail", "-c", setupStep], { cwd: dir, encoding: "utf8", env });
  const setupCalls = existsSync(logFile) ? readFileSync(logFile, "utf8").trim().split("\n").filter(Boolean) : [];
  writeFileSync(logFile, "");
  mkdirSync(join(runnerTemp, "cli"), { recursive: true });
  mkdirSync(join(dir, "out"), { recursive: true });
  const cleanup = spawnSync("bash", ["-euo", "pipefail", "-c", [cleanupStep, removeFiles].join("\n")], {
    cwd: dir,
    encoding: "utf8",
    env: { ...env, DOCKER_CONFIG: join(runnerTemp, "docker-config") },
  });
  const cleanupCalls = existsSync(logFile) ? readFileSync(logFile, "utf8").trim().split("\n").filter(Boolean) : [];
  return { dir, runnerTemp, dockerConfig: join(runnerTemp, "docker-config"), setup, setupCalls, cleanup, cleanupCalls };
}

test("the builder setup creates and passes a job-scoped Docker context on DinD TLS runners", { skip: workflowSkip }, () => {
  for (const tlsEnv of [
    { DOCKER_HOST: "tcp://127.0.0.1:2376", DOCKER_TLS_VERIFY: "1" },
    { DOCKER_HOST: "tcp://127.0.0.1:2376", DOCKER_CERT_PATH: "/certs/client" },
  ]) {
    const r = replayBuilderAndCleanup({ dockerEnv: tlsEnv });
    assert.equal(r.setup.status, 0, r.setup.stderr);
    assert.deepEqual(r.setupCalls, [
      `${r.dockerConfig}|context create cd-qualify-42-1-ctx`,
      `${r.dockerConfig}|buildx create --name cd-qualify-42-1 --driver docker-container --bootstrap cd-qualify-42-1-ctx`,
      `${r.dockerConfig}|login ghcr.io -u owner --password-stdin`,
    ]);
  }
});

test("the builder setup keeps the original buildx create command on non-TLS runners", { skip: workflowSkip }, () => {
  const r = replayBuilderAndCleanup();
  assert.equal(r.setup.status, 0, r.setup.stderr);
  assert.deepEqual(r.setupCalls, [
    `${r.dockerConfig}|buildx create --name cd-qualify-42-1 --driver docker-container --bootstrap`,
    `${r.dockerConfig}|login ghcr.io -u owner --password-stdin`,
  ]);
});

test("the cleanup step removes the builder, context and job Docker config after a builder failure", { skip: workflowSkip }, () => {
  const r = replayBuilderAndCleanup({
    dockerEnv: { DOCKER_HOST: "tcp://127.0.0.1:2376", DOCKER_TLS_VERIFY: "1" },
    failBuildxCreate: true,
  });
  assert.notEqual(r.setup.status, 0, "simulated buildx create failure must fail setup");
  assert.equal(r.cleanup.status, 0, r.cleanup.stderr);
  assert.deepEqual(r.cleanupCalls, [
    `${r.dockerConfig}|buildx prune --builder cd-qualify-42-1 --force --keep-storage 20gb`,
    `${r.dockerConfig}|buildx rm --keep-state cd-qualify-42-1`,
    `${r.dockerConfig}|context rm -f cd-qualify-42-1-ctx`,
  ]);
  assert.equal(existsSync(r.dockerConfig), false, "job DOCKER_CONFIG must be removed");
  assert.equal(existsSync(join(r.runnerTemp, "cli")), false, "temp cli dir must be removed");
  assert.equal(existsSync(join(r.dir, "out")), false, "out dir must be removed");
});

// Evaluates the workflow's concurrency expressions; GitHub's &&, || and loose == match JavaScript's.
function concurrency(github, inputs = {}) {
  const block = readFileSync(WORKFLOW, "utf8").match(/^concurrency:\n  group: (.+)\n  cancel-in-progress: (.+)$/m);
  assert.ok(block, "workflow lacks a concurrency block");
  const format = (f, ...args) => f.replace(/\{(\d)\}/g, (_, i) => args[i]);
  const [group, cancel] = block.slice(1).map((text) => text.replace(/\$\{\{ (.+?) \}\}/g, (_, x) => new Function("github", "inputs", "format", `return ${x}`)(github, inputs, format)));
  return { group, cancel: cancel === "true" };
}

test("nothing builds on a push, and no build cancels another commit's", { skip: workflowSkip }, () => {
  assert.doesNotMatch(readFileSync(WORKFLOW, "utf8"), /^ {2}push:/m);
  const planned = concurrency({ event_name: "schedule" }, { sha: SHA });
  assert.equal(planned.cancel, false);
  assert.notEqual(planned.group, concurrency({ event_name: "schedule" }, { sha: PIN }).group);
  assert.notEqual(planned.group, concurrency({ event_name: "workflow_dispatch" }, { sha: SHA }).group, "a refused manual run cannot displace a slot's build");
});

test("a manual run still builds only commits of main", { skip: workflowSkip }, () => {
  assert.ok(readFileSync(WORKFLOW, "utf8").includes('git -C src merge-base --is-ancestor "$TARGET_SHA" "$GITHUB_SHA"\n'));
});

test("only the qualification build skips the type check that CI did for the commit", { skip: workflowSkip }, () => {
  assert.match(readFileSync(WORKFLOW, "utf8"), /publish web "\$WEB_PACKAGE" Dockerfile\.web \\\n +--build-arg "NEXT_SKIP_TYPECHECK=1"/);
  const web = dockerfile("Dockerfile.web");
  const arg = web.search(/^ARG NEXT_SKIP_TYPECHECK\nENV NEXT_SKIP_TYPECHECK=\$NEXT_SKIP_TYPECHECK$/m);
  assert.ok(arg > web.indexOf(" AS builder") && arg < web.indexOf("@multica/web build"), "off by default, set before the build");
});

test("a cold cache can be seeded without any settings change, and a variable tightens the limit", { skip: workflowSkip }, () => {
  assert.ok(readFileSync(WORKFLOW, "utf8").includes("\n    timeout-minutes: ${{ fromJSON(vars.CD_BUILD_TIMEOUT_MINUTES || '100') }}\n"));
});

test("the builder keeps one name per runner so later jobs reattach its cache", { skip: workflowSkip }, () => {
  const wf = readFileSync(WORKFLOW, "utf8");
  assert.match(wf, /BUILDER="cd-qualify-\$\{RUNNER_NAME\}"/);
  assert.doesNotMatch(wf, /BUILDER: cd-qualify-\$\{\{ github\.run_id/);
});

// Replays the image step with a stub Docker that holds each build until the other has started.
function replayImageStep({ fail = "", stamped = true } = {}) {
  const run = readFileSync(WORKFLOW, "utf8").match(/- name: Build or reuse immutable server and web images\n {8}run: \|\n((?: {10}.*\n|\n)+)/)?.[1];
  assert.ok(run, "workflow lacks the image step");
  const dir = mkdtempSync(join(tmpdir(), "cd-qualify-images-"));
  for (const sub of ["bin", "src", "tmp"]) mkdirSync(join(dir, sub));
  writeFileSync(join(dir, "src", "Dockerfile"), stamped ? "-X main.buildCommit=${COMMIT}\n" : "-X main.commit=${COMMIT}\n");
  symlinkSync(fileURLToPath(new URL("..", import.meta.url)), join(dir, "tools"), "dir");
  writeFileSync(join(dir, "bin", "docker"), `#!/usr/bin/env bash
case "$*" in
  "buildx imagetools inspect "*".Manifest"*)
    kind=backend; [[ "$4" == *-web[:@]* ]] && kind=web
    if [ -f "built-$kind" ]; then cat "built-$kind"; else echo "ERROR: $4: not found" >&2; exit 1; fi ;;
  "buildx imagetools inspect "*) echo "$TARGET_SHA $BUILD_VERSION" ;;
  "buildx build "*)
    kind=backend other=web; [[ "$*" == *Dockerfile.web* ]] && kind=web other=backend
    touch "started-$kind"
    printf '%s\\n' "$@" > "args-$kind"
    for _ in $(seq 100); do [ -f "started-$other" ] && break; sleep 0.05; done
    [ -f "started-$other" ] || { echo "builds did not run concurrently" >&2; exit 1; }
    [ "$FAIL" = "$kind" ] && exit 1
    digest="sha256:$(printf %s "$kind" | sha256sum | cut -c1-64)"
    echo "{\\"digest\\":\\"$digest\\"}" > "built-$kind"
    while [ "$1" != --metadata-file ]; do shift; done
    echo "{\\"containerimage.digest\\":\\"$digest\\"}" > "$2" ;;
esac
`);
  chmodSync(join(dir, "bin", "docker"), 0o755);
  const output = join(dir, "env");
  writeFileSync(output, "");
  const env = childEnv({
    PATH: `${join(dir, "bin")}:${process.env.PATH}`, FAIL: fail, RUNNER_TEMP: join(dir, "tmp"), GITHUB_ENV: output, BUILDER: "b",
    TARGET_SHA: SHA, BUILD_VERSION: VER, BUILD_DATE: "2026-12-20", BACKEND_PACKAGE: "fork-backend", WEB_PACKAGE: "fork-web",
    GITHUB_REPOSITORY: "acme/fork", GITHUB_REPOSITORY_OWNER: "Acme", GITHUB_SERVER_URL: "https://example.invalid",
  });
  const result = spawnSync("bash", ["-e", "-c", run.replace(/^ {10}/gm, "")], { cwd: dir, env, encoding: "utf8" });
  const webArgs = existsSync(join(dir, "args-web")) ? readFileSync(join(dir, "args-web"), "utf8").split("\n") : [];
  return { ...result, webArgs, env: readFileSync(output, "utf8"), started: ["backend", "web"].filter((k) => existsSync(join(dir, `started-${k}`))) };
}

test("server and web images build concurrently and both reach the tuple", { skip: workflowSkip }, () => {
  const green = replayImageStep();
  assert.equal(green.status, 0, green.stderr);
  for (const kind of ["BACKEND", "WEB"]) assert.match(green.env, new RegExp(`^${kind}_DIGEST=sha256:[0-9a-f]{64}$`, "m"));
  assert.match(green.env, /^BACKEND_IMAGE=ghcr\.io\/acme\/fork-backend$/m);
});

// /changelog shows "<commit> · <date>": without both build args the stamp is empty (RC-232).
test("the web image is stamped with the commit and its date", { skip: workflowSkip }, () => {
  const { webArgs } = replayImageStep();
  const web = dockerfile("Dockerfile.web");
  for (const [name, value] of [["NEXT_PUBLIC_APP_COMMIT", SHA], ["NEXT_PUBLIC_BUILD_DATE", "2026-12-20"]]) {
    assert.ok(webArgs.includes(`${name}=${value}`), `the web build lacks ${name}`);
    assert.match(web, new RegExp(`^ARG ${name}\\nENV ${name}=\\$${name}$`, "m"), `Dockerfile.web drops ${name}`);
  }
});

test("cd-deploy.yml grants the build every permission the called workflow declares", { skip: workflowSkip }, () => {
  const declared = readFileSync(WORKFLOW, "utf8").match(/^permissions:\n((?: .*\n)+)/m)[1].match(/^  [\w-]+: \w+$/gm);
  const deploy = readFileSync(repoFile(".github/workflows/cd-deploy.yml"), "utf8");
  const granted = deploy.match(/^  build:\n(?: {4}.*\n)*? {4}permissions:\n((?: {6}.*\n)+)/m)[1].match(/[\w-]+: \w+$/gm);
  for (const permission of declared) assert.ok(granted.includes(permission.trim()), `the build job does not grant ${permission.trim()}`);
});

for (const kind of ["backend", "web"]) {
  test(`a failing ${kind} build fails the step and records no tuple`, { skip: workflowSkip }, () => {
    const red = replayImageStep({ fail: kind });
    assert.notEqual(red.status, 0);
    assert.deepEqual(red.started, ["backend", "web"]);
    assert.equal(red.env, "");
  });
}

test("a target whose Dockerfile does not stamp the CLI is refused before any build", { skip: workflowSkip }, () => {
  const red = replayImageStep({ stamped: false });
  assert.notEqual(red.status, 0);
  assert.match(red.stdout, /::error::.*predates the CLI stamp/);
  assert.deepEqual(red.started, []);
});
