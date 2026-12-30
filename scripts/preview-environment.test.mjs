import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { createServer, request } from "node:http";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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

function send(port, path, headers) {
  return new Promise((resolve, reject) => {
    const req = request({ hostname: "127.0.0.1", port, path, headers }, (res) => {
      res.resume();
      resolve(res);
    });
    req.on("upgrade", (res, socket) => {
      socket.destroy();
      resolve(res);
    });
    req.on("error", reject);
    req.end();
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
    `volume exists ${instance}-db`,
    `volume rm ${instance}-db`,
    `volume exists ${instance}-uploads`,
    `volume rm ${instance}-uploads`,
  ]);
});
