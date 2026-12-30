import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { createServer, request } from "node:http";
import { createServer as createTLSServer } from "node:https";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout } from "node:timers/promises";
import { fileURLToPath } from "node:url";

test("declares a daemon-owned preview with a separate readiness probe and a bounded lifetime", () => {
  const config = readFileSync(new URL("../.multica/environments.toml", import.meta.url), "utf8");
  const preview = /^\[environments\.preview\]\n([^[]+)/m.exec(config)?.[1];
  assert.ok(preview, "multica env start preview needs a repository declaration");
  assert.match(preview, /^ready = "http:\/\/127\.0\.0\.1:\$MULTICA_PORT\/__preview_ready"/m);
  assert.match(preview, /^stop = "bash scripts\/preview-environment\.sh stop"/m);
  assert.match(preview, /^ttl = "\d+h"/m);
});

async function listen(server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return server.address().port;
}

function send(port, path, headers, body) {
  return new Promise((resolve, reject) => {
    const req = request({ hostname: "127.0.0.1", port, path, headers, method: body === undefined ? "GET" : "POST" }, (res) => {
      res.setEncoding("utf8");
      res.body = "";
      res.on("data", (chunk) => { res.body += chunk; });
      res.on("end", () => resolve(res));
    });
    req.on("upgrade", (res, socket) => {
      socket.destroy();
      resolve(res);
    });
    req.on("error", reject);
    req.end(body);
  });
}

test("keeps DNS-host cookies off the preview and forwards only same-origin WebSocket upgrades", { timeout: 5000 }, async (t) => {
  const web = createServer((req, res) => res.writeHead(200, { "x-seen-host": req.headers.host }).end());
  const api = createServer();
  api.on("upgrade", (req, socket) => {
    socket.end("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n");
  });

  const portReservation = createServer();
  const [webPort, apiPort, port] = await Promise.all([listen(web), listen(api), listen(portReservation)]);
  t.after(() => { web.close(); api.close(); });
  await new Promise((resolve) => portReservation.close(resolve));

  const dns = "machine.tailnet.ts.net";
  const ip = "100.64.0.1";
  const gateway = spawn(process.execPath, [
    fileURLToPath(new URL("./preview-gateway.mjs", import.meta.url)), port, webPort, apiPort, dns, ip,
  ]);
  const exited = once(gateway, "exit");
  t.after(async () => { gateway.kill(); await exited; });
  for (let attempt = 0; ; attempt++) {
    try {
      const ready = await send(port, "/__preview_ready", { host: `127.0.0.1:${port}` });
      assert.equal(ready.statusCode, 204);
      break;
    } catch (error) {
      if (error.code !== "ECONNREFUSED" || attempt === 40) throw error;
      await setTimeout(25);
    }
  }

  const host = `${ip}:${port}`;
  const redirect = await send(port, "/example/issues", { host: `${dns}:${port}`, cookie: "multica_auth=other-session" });
  assert.equal(redirect.statusCode, 307);
  assert.equal(redirect.headers.location, `http://${host}/example/issues`);
  assert.equal(redirect.headers["x-seen-host"], undefined);
  const asset = await send(port, "/_next/static/bundle.js", { host });
  assert.equal(asset.statusCode, 200);
  assert.equal(asset.headers["x-seen-host"], host);
  assert.equal((await send(port, "/login", { host: "lan.example.test" })).statusCode, 421);

  const upgrade = { host, connection: "Upgrade", upgrade: "websocket" };
  assert.equal((await send(port, "/ws", { ...upgrade, origin: `http://${dns}:${port}` })).statusCode, 403);
  assert.equal((await send(port, "/ws", { ...upgrade, origin: `http://${host}` })).statusCode, 101);
});

test("an approved phone request delivers a code once to the initiating browser", { timeout: 5000 }, async (t) => {
  const repo = mkdtempSync(join(tmpdir(), "multica-preview-phone-"));
  t.after(() => rmSync(repo, { force: true, recursive: true }));
  execFileSync("git", ["init", "-q", repo]);

  const reservation = createServer();
  const port = await listen(reservation);
  await new Promise((resolve) => reservation.close(resolve));
  const state = join(repo, ".git", "multica-preview", String(port));
  const code = "012345";
  mkdirSync(state, { recursive: true });
  writeFileSync(join(state, "instance"), "multica-preview-" + "a".repeat(32) + "\n");
  writeFileSync(join(state, "code"), code + "\n", { mode: 0o600 });

  const dns = "preview.example.test";
  const ip = "100.64.0.1";
  const host = `${ip}:${port}`;
  const page = "/__preview_phone";
  const gateway = spawn(process.execPath, [
    fileURLToPath(new URL("./preview-gateway.mjs", import.meta.url)),
    port, 1, 1, dns, ip, "", "7200", state,
  ]);
  const exited = once(gateway, "exit");
  t.after(async () => { gateway.kill(); await exited; });
  for (let attempt = 0; ; attempt++) {
    try {
      const ready = await send(port, "/__preview_ready", { host: `127.0.0.1:${port}` });
      assert.equal(ready.statusCode, 204);
      break;
    } catch (error) {
      if (error.code !== "ECONNREFUSED" || attempt === 40) throw error;
      await setTimeout(25);
    }
  }
  assert.equal((await send(port, page, { host: "lan.example.test" })).statusCode, 421);
  const get = () => send(port, page, { host });
  const request = await get();
  assert.equal(request.statusCode, 200);
  assert.match(request.headers["cache-control"], /no-store/);
  assert.equal(request.headers["referrer-policy"], "same-origin");
  assert.match(request.headers["content-security-policy"], /frame-ancestors 'none'/);
  assert.ok(!request.body.includes(`<code>${code}</code>`));
  const id = /<code>([a-f0-9]{32})<\/code>/.exec(request.body)?.[1];
  const token = /name="token" value="([a-f0-9]{32})"/.exec(request.body)?.[1];
  assert.ok(id && token && id !== token);
  const post = (token, origin = `http://${host}`) => send(port, page, {
    host, origin, "content-type": "application/x-www-form-urlencoded", "content-length": 38,
  }, `token=${token}`);
  assert.equal((await post(token)).statusCode, 202);

  const script = fileURLToPath(new URL("./preview-environment.sh", import.meta.url));
  const approve = (id) => spawnSync("bash", [script, "approve-phone", id], {
    cwd: repo, encoding: "utf8",
    env: { ...process.env, MULTICA_PORT: String(port), MULTICA_ENVIRONMENT: "preview" },
  });
  assert.notEqual(approve("../code").status, 0);
  const approval = approve(id);
  assert.equal(approval.status, 0, approval.stderr);
  assert.ok(!approval.stdout.includes(code));
  assert.equal((await post(token, "http://unrelated.test")).statusCode, 403);
  assert.equal((await post(id)).statusCode, 202);
  assert.ok(!(await get()).body.includes(`<code>${code}</code>`));

  const results = await Promise.all([post(token), post(token)]);
  assert.deepEqual(results.map(({ statusCode }) => statusCode).sort(), [200, 202]);
  const approved = results.find(({ statusCode }) => statusCode === 200);
  assert.match(approved.body, /<code>012345<\/code>/);
  assert.match(approved.body, /href="\/login"/);
  assert.equal(approved.headers["set-cookie"], undefined);
});

test("preview workflow checks same-repository PRs without requiring a branch suffix", (t) => {
  const workflow = readFileSync(new URL("../.github/workflows/preview-images.yml", import.meta.url), "utf8");
  assert.match(workflow, /^    if: \$\{\{ github\.event\.pull_request\.head\.repo\.full_name == github\.repository \}\}$/m);
  assert.match(workflow, /ref: \$\{\{ github\.event\.pull_request\.head\.sha \}\}/);

  const select = /id: changes\n[\s\S]*?run: \|\n([\s\S]*?)      - name: Build/.exec(workflow)?.[1];
  assert.ok(select);
  const repo = mkdtempSync(join(tmpdir(), "multica-preview-diff-"));
  t.after(() => rmSync(repo, { force: true, recursive: true }));
  const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8" }).trim();
  git("init", "-q", "-b", "web-change");
  const commit = () => {
    git("add", "-A");
    git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", "Fixture");
  };
  mkdirSync(join(repo, "apps/web"), { recursive: true });
  writeFileSync(join(repo, "apps/web/client.ts"), "before");
  commit();
  const base = git("rev-parse", "HEAD");
  const output = join(repo, "selection");
  const check = (expected) => {
    execFileSync("bash", ["-c", select.replace(/^ {10}/gm, "")], {
      cwd: repo, env: { ...process.env, BASE_SHA: base, GITHUB_OUTPUT: output },
    });
    assert.equal(readFileSync(output, "utf8").trim(), `build=${expected}`);
    rmSync(output);
  };
  writeFileSync(join(repo, "README.md"), "Docs only");
  commit();
  check(false);
  git("mv", "apps/web/client.ts", "moved.ts");
  commit();
  check(true);
});

test("the stop hook removes the selected preview and can be retried", (t) => {
  const repo = mkdtempSync(join(tmpdir(), "multica-preview-test-"));
  t.after(() => rmSync(repo, { force: true, recursive: true }));
  execFileSync("git", ["init", "-q", repo]);

  const state = join(repo, ".git", "multica-preview");
  const current = join(state, "41220");
  const other = join(state, "41230");
  const instance = "multica-preview-" + "a".repeat(32);
  mkdirSync(current, { recursive: true });
  mkdirSync(other);
  writeFileSync(join(current, "instance"), instance + "\n");
  writeFileSync(join(other, "instance"), "multica-preview-" + "b".repeat(32) + "\n");

  const trace = join(repo, "podman-calls");
  writeFileSync(join(repo, "podman"), '#!/bin/sh\nprintf "%s\\n" "$*" >> "$TRACE"\n', { mode: 0o755 });
  const script = fileURLToPath(new URL("./preview-environment.sh", import.meta.url));
  const stop = () => execFileSync("bash", [script, "stop"], {
    cwd: repo,
    env: {
      ...process.env, PATH: `${repo}:${process.env.PATH}`, TRACE: trace,
      MULTICA_PORT: "41220", MULTICA_ENVIRONMENT: "preview",
    },
  });

  stop();
  stop();
  assert.equal(existsSync(current), false);
  assert.equal(existsSync(other), true);
  assert.deepEqual(readFileSync(trace, "utf8").trim().split("\n"), [
    `pod rm --force --ignore --time 5 ${instance}`,
  ]);
});

test("start requires verified prebuilt images before creating preview state", (t) => {
  const repo = mkdtempSync(join(tmpdir(), "multica-preview-images-"));
  t.after(() => rmSync(repo, { force: true, recursive: true }));
  const root = fileURLToPath(new URL("..", import.meta.url));
  const trace = join(repo, "podman-calls");
  writeFileSync(join(repo, "podman"), `#!/bin/sh
printf '%s\n' "$1 $2" >> "$TRACE"
case "$1" in
  info) echo true ;;
  image) exit 125 ;;
  build) exit 23 ;;
esac
`, { mode: 0o755 });
  // Make the previous fallback reach its attempted build without the real tailnet.
  writeFileSync(join(repo, "tailscale"), `#!/bin/sh
echo '{"BackendState":"Running","Self":{"DNSName":"machine.tailnet.ts.net.","TailscaleIPs":["100.64.0.1"]}}'
`, { mode: 0o755 });

  const script = fileURLToPath(new URL("./preview-environment.sh", import.meta.url));
  const start = spawnSync("bash", [script, "start"], {
    cwd: root,
    encoding: "utf8",
    timeout: 5000,
    env: {
      ...process.env, PATH: `${repo}:${process.env.PATH}`, TRACE: trace,
      MULTICA_PORT: "41220", MULTICA_ENVIRONMENT: "preview",
    },
  });
  assert.notEqual(start.status, 0);
  assert.deepEqual(readFileSync(trace, "utf8").trim().split("\n"), ["info --format", "image inspect"]);
  assert.match(start.stderr, /Load the verified preview-images artifact/);
});

test("shares one preview code as ciphertext for the supplied recipient", (t) => {
  const repo = mkdtempSync(join(tmpdir(), "multica-preview-share-"));
  t.after(() => rmSync(repo, { force: true, recursive: true }));
  execFileSync("git", ["init", "-q", repo]);
  const state = join(repo, ".git", "multica-preview", "41220");
  mkdirSync(state, { recursive: true });
  const code = "012345\n";
  writeFileSync(join(state, "code"), code, { mode: 0o600 });

  const key = join(repo, "recipient.pem");
  const publicKey = join(repo, "recipient.pub.pem");
  execFileSync("openssl", ["genpkey", "-quiet", "-algorithm", "RSA", "-pkeyopt", "rsa_keygen_bits:2048", "-out", key]);
  execFileSync("openssl", ["pkey", "-in", key, "-pubout", "-out", publicKey]);
  const script = fileURLToPath(new URL("./preview-environment.sh", import.meta.url));
  const share = (port) => spawnSync("bash", [script, "share-code", publicKey], {
    cwd: repo,
    env: { ...process.env, MULTICA_PORT: port, MULTICA_ENVIRONMENT: "preview" },
  });
  const result = share("41220");
  assert.equal(result.status, 0, result.stderr.toString());
  assert.equal(result.stderr.includes(code.trim()), false);
  assert.equal(result.stdout.includes(code.trim()), false);
  assert.equal(execFileSync("openssl", [
    "pkeyutl", "-decrypt", "-inkey", key,
    "-pkeyopt", "rsa_padding_mode:oaep", "-pkeyopt", "rsa_oaep_md:sha256",
  ], { input: result.stdout, encoding: "utf8" }), code);

  const missing = share("41230");
  assert.notEqual(missing.status, 0);
  assert.equal(missing.stdout.length, 0);
  assert.equal(existsSync(join(repo, ".git", "multica-preview", "41230.lock")), false);
});

test("fails with a clear diagnostic when the tailnet bridge speaks HTTPS", { timeout: 7000 }, async (t) => {
  const temp = mkdtempSync(join(tmpdir(), "multica-preview-https-"));
  t.after(() => rmSync(temp, { force: true, recursive: true }));
  const key = join(temp, "key.pem");
  const cert = join(temp, "cert.pem");
  execFileSync("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-noenc", "-subj",
    "/CN=preview.example.test", "-keyout", key, "-out", cert], { stdio: "ignore" });
  const bridge = createTLSServer({ key: readFileSync(key), cert: readFileSync(cert) });
  bridge.listen(0, "127.0.0.2");
  await once(bridge, "listening");
  const port = bridge.address().port;
  const gateway = spawn(process.execPath, [
    fileURLToPath(new URL("./preview-gateway.mjs", import.meta.url)), port, 1, 1, "preview.example.test", "127.0.0.2",
  ]);
  let stderr = "";
  gateway.stderr.on("data", (chunk) => { stderr += chunk; });
  const exited = once(gateway, "close");
  t.after(async () => { gateway.kill(); await exited; bridge.close(); });
  const [code] = await exited;
  assert.equal(code, 1);
  assert.match(stderr, /requires the daemon's HTTP tailnet bridge/i);
});

test("starts time-bounded containers with temporary data and sweeps only expired state", (t) => {
  const repo = mkdtempSync(join(tmpdir(), "multica-preview-expiry-"));
  t.after(() => rmSync(repo, { force: true, recursive: true }));
  const state = join(repo, ".git", "multica-preview");
  const expired = join(state, "41220");
  const current = join(state, "41240");
  const oldInstance = "multica-preview-" + "a".repeat(32);
  mkdirSync(expired, { recursive: true });
  mkdirSync(current);
  writeFileSync(join(expired, "instance"), oldInstance + "\n");
  writeFileSync(join(current, "instance"), "multica-preview-" + "b".repeat(32) + "\n");
  const threeHoursAgo = new Date(Date.now() - 3 * 60 * 60 * 1000);
  utimesSync(expired, threeHoursAgo, threeHoursAgo);
  const executable = (name, body) => writeFileSync(join(repo, name), "#!/bin/sh\n" + body, { mode: 0o755 });
  const sha = "a".repeat(40);
  const version = "0.18.0-20261230-0800";
  executable("git", `case "$*" in
  "rev-parse --show-toplevel") pwd ;;
  "rev-parse --path-format=absolute --git-path "*) printf '%s/.git/%s\\n' "$PWD" "$4" ;;
  "rev-parse HEAD") echo ${sha} ;;
  show*) echo 2026-12-30T08:00:00+07:00 ;;
  diff*) exit 0 ;;
  *) exit 2 ;;
esac`);
  executable("podman", `printf '%s\\n' "$*" >> "$TRACE"
case "$1 $2" in
  "info --format") echo true ;;
  "image inspect") echo '${sha} ${version}' ;;
esac`);
  executable("node", `case "$1" in scripts/cd-qualify.mjs) echo ${version} ;; esac`);
  executable("tailscale", `echo '{"BackendState":"Running","Self":{"DNSName":"preview.example.ts.net.","TailscaleIPs":["100.64.0.1"]}}'`);
  executable("curl", `echo '{"commit":"${sha}","version":"${version}"}'`);
  const trace = join(repo, "podman-calls");
  const result = spawnSync("bash", [fileURLToPath(new URL("./preview-environment.sh", import.meta.url)), "start"], {
    cwd: repo, encoding: "utf8", timeout: 7000,
    env: { ...process.env, PATH: `${repo}:${process.env.PATH}`, TRACE: trace,
      MULTICA_ENVIRONMENT: "preview", MULTICA_PORT: "41230" },
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(existsSync(expired), false);
  assert.equal(existsSync(current), true);
  const commands = readFileSync(trace, "utf8").trim().split("\n");
  assert.ok(commands.includes(`pod rm --force --ignore --time 5 ${oldInstance}`));
  assert.ok(commands.some((command) => command.startsWith("pod create --exit-policy stop ")));
  const runs = commands.filter((command) => command.startsWith("run "));
  assert.equal(runs.length, 3);
  assert.ok(runs.every((command) => command.includes("--rm --timeout 7200")));
  assert.ok(runs.some((command) => command.includes("--tmpfs /var/lib/postgresql/data:")));
  assert.ok(runs.some((command) => command.includes("--tmpfs /app/data/uploads:")));
  assert.ok(!commands.some((command) => command.startsWith("volume create ")));
});

test("gateway stops independently when its lifetime expires", { timeout: 5000 }, async (t) => {
  const reservation = createServer();
  const port = await listen(reservation);
  await new Promise((resolve) => reservation.close(resolve));
  const gateway = spawn(process.execPath, [
    fileURLToPath(new URL("./preview-gateway.mjs", import.meta.url)), port, 1, 1, "preview.example.test", "127.0.0.2", "", 1,
  ]);
  const exited = once(gateway, "exit");
  t.after(async () => { gateway.kill(); await exited; });
  assert.deepEqual(await exited, [0, null]);
});
