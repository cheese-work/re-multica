// Deploy-host only: keys never enter images or qualification jobs.
import { createPrivateKey, createPublicKey, createHash, sign } from "node:crypto";
import { existsSync, readFileSync, writeFileSync, openSync, closeSync, fsyncSync, renameSync, mkdirSync, mkdtempSync, rmSync, statSync, realpathSync } from "node:fs";
import { join, dirname } from "node:path";
import { execFileSync, spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const hash = b => createHash("sha256").update(b).digest("hex");
function durable(path, bytes, mode = 0o644) {
  writeFileSync(path + ".tmp", bytes, { mode });
  const fd = openSync(path + ".tmp", "r");
  try { fsyncSync(fd); } finally { closeSync(fd); }
  renameSync(path + ".tmp", path);
  const dir = openSync(dirname(path), "r");
  try { fsyncSync(dir); } finally { closeSync(dir); }
}

// Caller holds the publisher lock. Reserve a durable counter before publishing:
// a failed attempt burns a generation. State is outside the served directory.
export function publish(o) {
  const origin = new URL(o.origin);
  if (origin.protocol !== "https:" || !origin.hostname.endsWith(".ts.net") || origin.origin !== o.origin)
    throw Error("release origin must be an HTTPS tailnet origin without a path");
  if (!/^v?\d+\.\d+\.\d+(?:-\d{8}-\d{4})?$/.test(o.version) || !/^[a-z0-9-]+$/.test(o.channel))
    throw Error("invalid release version or channel");
  mkdirSync(o.root, { recursive: true });
  mkdirSync(o.state, { recursive: true, mode: 0o700 });
  const root = realpathSync(o.root), state = realpathSync(o.state), keyPath = realpathSync(o.key);
  const outside = p => p !== root && !p.startsWith(root + "/");
  if (!outside(state) || !outside(keyPath) || (statSync(keyPath).mode & 0o077) || (statSync(state).mode & 0o077))
    throw Error("private state and owner-only signing key must be outside the served root");
  const key = createPrivateKey(readFileSync(keyPath));
  if (key.asymmetricKeyType !== "ed25519") throw Error("expected Ed25519 private key");
  const counter = join(state, "generation");
  let seen = 0;
  try { seen = Number(readFileSync(counter, "utf8")); } catch (e) { if (e.code !== "ENOENT") throw e; }
  if ((seen === 0 && existsSync(join(root, "policy.json"))) || !Number.isSafeInteger(seen) || seen < 0) throw Error("invalid generation counter");
  const generation = seen + 1;
  if (!Number.isSafeInteger(generation)) throw Error("generation exhausted");
  const temp = mkdtempSync(join(state, "archive-"));
  try {
    const binary = readFileSync(o.binary);
    if (!binary.length || binary.length > 200 * 1024 * 1024) throw Error("invalid binary size");
    writeFileSync(join(temp, "multica"), binary, { mode: 0o755 });
    const archive = execFileSync("tar", ["-czf", "-", "-C", temp, "multica"], { maxBuffer: 256 * 1024 * 1024 });
    const name = "multica-linux-amd64-" + generation + "-" + hash(archive) + ".tar.gz";
    const base = o.version.replace(/^v/, "").split("-")[0];
    const policy = { Schema: 1, HelperProtocol: 1, Generation: generation,
      ExpiresAt: new Date(new Date(o.now ?? Date.now()).getTime() + 86400000).toISOString(),
      Channel: o.channel, Version: o.version, OS: "linux", Arch: "amd64", ArtifactURL: o.origin + "/" + name,
      ArchiveSHA256: hash(archive), BinarySHA256: hash(binary), ServerMin: base, ServerMax: base };
    const payload = Buffer.from(JSON.stringify(policy));
    const envelope = JSON.stringify({ payload: payload.toString("base64"), signature: sign(null, payload, key).toString("base64") });
    durable(counter, String(generation), 0o600);
    durable(join(root, name), archive);
    durable(join(root, "policy.json"), envelope);
    return { generation, public_key: createPublicKey(key).export({ format: "der", type: "spki" }).subarray(-32).toString("base64") };
  } finally { rmSync(temp, { recursive: true, force: true }); }
}

// Verify supplies the commit actually served, including a restored predecessor.
export function deploy(config, served) {
  const cfg = Object.fromEntries(readFileSync(config, "utf8").split("\n").map(l => l.match(/^([A-Z_]+)=(.*)$/)).filter(Boolean).map(m => [m[1], m[2]]));
  for (const k of ["STATE_DIR", "BACKEND_CONTAINER", "RELEASE_ROOT", "RELEASE_STATE", "RELEASE_KEY", "RELEASE_ORIGIN"])
    if (!cfg[k]) throw Error("host config lacks " + k);
  const run = (cmd, args) => execFileSync(cmd, args, { encoding: "utf8", timeout: 60000 }).trim();
  const m = JSON.parse(readFileSync(join(cfg.STATE_DIR, "marker.json"), "utf8"));
  if (!/^[a-f0-9]{40}$/.test(served ?? "") || m.sha !== served) throw Error("served commit does not match deploy marker");
  const podman = cfg.PODMAN || "podman";
  const inspect = () => run(podman, ["inspect", cfg.BACKEND_CONTAINER, "--format", "{{.ImageName}}|{{.State.Status}}"]);
  if (inspect() !== m.backend + "|running") throw Error("running backend differs from served marker");
  mkdirSync(cfg.RELEASE_STATE, { recursive: true, mode: 0o700 });
  const temp = mkdtempSync(join(cfg.RELEASE_STATE, "binary-"));
  try {
    const binary = join(temp, "multica");
    run(podman, ["cp", cfg.BACKEND_CONTAINER + ":/app/multica", binary]);
    const labels = JSON.parse(run(podman, ["image", "inspect", m.backend, "--format", "{{json .Labels}}"]));
    if (labels["org.opencontainers.image.revision"] !== served) throw Error("image commit differs from served commit");
    if (inspect() !== m.backend + "|running") throw Error("backend changed during extraction");
    return publish({ root: cfg.RELEASE_ROOT, state: cfg.RELEASE_STATE, key: cfg.RELEASE_KEY,
      origin: cfg.RELEASE_ORIGIN, channel: "stable", binary, version: labels["org.opencontainers.image.version"] });
  } finally { rmSync(temp, { recursive: true, force: true }); }
}

if (process.argv[1] && existsSync(process.argv[1]) && realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const [config, served, locked] = process.argv.slice(2);
    if (locked === "--locked") console.log(JSON.stringify(deploy(config, served)));
    else {
      const cfg = readFileSync(config, "utf8").match(/^RELEASE_STATE=(.+)$/m)?.[1];
      if (!cfg) throw Error("host config lacks RELEASE_STATE");
      mkdirSync(cfg, { recursive: true, mode: 0o700 });
      const r = spawnSync("flock", ["-x", join(cfg, "publisher.lock"), process.execPath, fileURLToPath(import.meta.url), config, served, "--locked"], { stdio: "inherit" });
      if (r.error || r.status !== 0) throw Error("release publication failed");
    }
  } catch { console.error("::error::daemon release publication failed; check private host configuration and served image"); process.exitCode = 1; }
}
