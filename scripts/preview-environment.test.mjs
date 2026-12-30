import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createServer, request } from "node:http";
import { readFileSync } from "node:fs";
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
