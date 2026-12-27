// Deploy-host only: keys never enter images or qualification jobs.
import { createPrivateKey, createPublicKey, createHash, sign, verify } from "node:crypto";
import { existsSync, readFileSync, writeFileSync, openSync, closeSync, fsyncSync, renameSync, mkdirSync, mkdtempSync, rmSync, statSync, realpathSync, readdirSync, unlinkSync } from "node:fs";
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
    // Policies last 24h. Keep archives for 48h, including time for in-flight reads.
    for (const entry of readdirSync(root, { withFileTypes: true })) {
      if (!entry.isFile() || entry.name === name || !/^multica-linux-amd64-\d+-[a-f0-9]{64}\.tar\.gz$/.test(entry.name)) continue;
      try { if (statSync(join(root, entry.name)).mtimeMs < Date.now() - 172800000) unlinkSync(join(root, entry.name)); }
      catch { console.log("::notice::old daemon archive cleanup failed; publication succeeded"); }
    }
    return { generation, public_key: createPublicKey(key).export({ format: "der", type: "spki" }).subarray(-32).toString("base64") };
  } finally { rmSync(temp, { recursive: true, force: true }); }
}

const releaseKeys = ["RELEASE_ROOT", "RELEASE_STATE", "RELEASE_KEY", "RELEASE_ORIGIN"];
function configuration(config) {
  const cfg = Object.fromEntries(readFileSync(config, "utf8").split("\n").map(l => l.match(/^([A-Z_]+)=(.*)$/)).filter(Boolean).map(m => [m[1], m[2]]));
  const present = releaseKeys.filter(k => cfg[k]);
  if (!present.length) {
    console.log("::notice::daemon release publication not configured; skipping");
    return null;
  }
  if (present.length !== releaseKeys.length) throw Error("partial release configuration");
  return cfg;
}

// Verify supplies the commit actually served, including a restored predecessor.
export function deploy(config, served) {
  const cfg = configuration(config);
  if (!cfg) return { skipped: true };
  for (const k of ["STATE_DIR", "BACKEND_CONTAINER"])
    if (!cfg[k]) throw Error("host config lacks " + k);
  const run = (cmd, args) => execFileSync(cmd, args, { encoding: "utf8", timeout: 60000 }).trim();
  const m = JSON.parse(readFileSync(join(cfg.STATE_DIR, "marker.json"), "utf8"));
  const renew = served === "--renew";
  if (renew) {
    if (m.state !== "clear" && !(m.state === "suspended" && m.rolledBackFrom)) throw Error("cannot renew an unfinished deploy");
    served = m.sha;
  }
  if (!/^[a-f0-9]{40}$/.test(served ?? "") || m.sha !== served) throw Error("served commit does not match deploy marker");
  const podman = cfg.PODMAN || "podman";
  const inspect = () => {
    const [name, digest, status] = run(podman, ["inspect", cfg.BACKEND_CONTAINER, "--format", "{{.ImageName}}|{{.ImageDigest}}|{{.State.Status}}"]).split("|");
    return name && digest && status === "running" ? name.replace(/@.*$/, "").replace(/:[^/]*$/, "") + "@" + digest : "";
  };
  if (inspect() !== m.backend) throw Error("running backend differs from served marker");
  mkdirSync(cfg.RELEASE_STATE, { recursive: true, mode: 0o700 });
  const temp = mkdtempSync(join(cfg.RELEASE_STATE, "binary-"));
  try {
    const labels = JSON.parse(run(podman, ["image", "inspect", m.backend, "--format", "{{json .Labels}}"]));
    if (labels["org.opencontainers.image.revision"] !== served) throw Error("image commit differs from served commit");
    if (renew) {
      // Only an authentic current approval can postpone renewal; key rotation forces it.
      let fresh = false;
      try {
        const e = JSON.parse(readFileSync(join(cfg.RELEASE_ROOT, "policy.json"), "utf8"));
        const payload = Buffer.from(e.payload, "base64"), p = JSON.parse(payload);
        fresh = verify(null, payload, createPublicKey(readFileSync(cfg.RELEASE_KEY)), Buffer.from(e.signature, "base64")) &&
          p.Version === labels["org.opencontainers.image.version"] && p.ArtifactURL.startsWith(cfg.RELEASE_ORIGIN + "/") &&
          p.Generation === Number(readFileSync(join(cfg.RELEASE_STATE, "generation"), "utf8")) && Date.parse(p.ExpiresAt) > Date.now() + 43200000;
      } catch { /* Missing or damaged policy is republished from the verified served image. */ }
      if (fresh) { console.log("::notice::daemon release policy still fresh; skipping renewal"); return { skipped: true }; }
    }
    const binary = join(temp, "multica");
    run(podman, ["cp", cfg.BACKEND_CONTAINER + ":/app/multica", binary]);
    if (inspect() !== m.backend) throw Error("backend changed during extraction");
    return publish({ root: cfg.RELEASE_ROOT, state: cfg.RELEASE_STATE, key: cfg.RELEASE_KEY,
      origin: cfg.RELEASE_ORIGIN, channel: "stable", binary, version: labels["org.opencontainers.image.version"] });
  } finally { rmSync(temp, { recursive: true, force: true }); }
}

if (process.argv[1] && existsSync(process.argv[1]) && realpathSync(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const [config, served, locked] = process.argv.slice(2);
    if (locked === "--locked") console.log(JSON.stringify(deploy(config, served)));
    else {
      const cfg = configuration(config);
      if (cfg) {
        mkdirSync(cfg.RELEASE_STATE, { recursive: true, mode: 0o700 });
        const r = spawnSync("flock", ["-x", join(cfg.RELEASE_STATE, "publisher.lock"), process.execPath, fileURLToPath(import.meta.url), config, served, "--locked"], { stdio: "inherit" });
        if (r.error || r.status !== 0) throw Error("release publication failed");
      }
    }
  } catch (error) { console.error("::error::daemon release publication failed: " + (error.code ?? error.message.split("\n")[0])); process.exitCode = 1; }
}
