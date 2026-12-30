// Keep the preview session on the tailnet IP. Cookies are scoped to hosts,
// so using the daemon's DNS name here would share cookies with other apps there.
import { createServer, request } from "node:http";
import { connect } from "node:tls";

const [port, webPort, apiPort, dns, ip, parent, ttl = "7200"] = process.argv.slice(2);
const browserHost = `${ip}:${port}`;
const loopbackHost = `127.0.0.1:${port}`;
const origin = `http://${browserHost}`;

function upstream(req, targetPort) {
  return request({
    hostname: "127.0.0.1",
    port: targetPort,
    path: req.url,
    method: req.method,
    headers: {
      ...req.headers,
      "x-forwarded-host": browserHost,
      "x-forwarded-port": port,
      "x-forwarded-proto": "http",
    },
  });
}

const gateway = createServer((req, res) => {
  if (req.headers.host === loopbackHost && req.url === "/__preview_ready") {
    res.writeHead(204).end();
    return;
  }
  if (req.headers.host !== browserHost) {
    const knownHost = req.headers.host === `${dns}:${port}` || req.headers.host === loopbackHost;
    if (knownHost && (req.method === "GET" || req.method === "HEAD") && req.url.startsWith("/")) {
      res.writeHead(307, { location: origin + req.url, "cache-control": "no-store" }).end();
    } else {
      res.writeHead(421).end();
    }
    return;
  }
  const target = upstream(req, webPort);
  target.on("response", (response) => {
    res.writeHead(response.statusCode, response.headers);
    response.pipe(res);
  });
  target.on("error", () => {
    if (!res.headersSent) res.writeHead(502).end();
    else res.destroy();
  });
  res.on("close", () => target.destroy());
  req.pipe(target);
});

gateway.on("upgrade", (req, socket, head) => {
  if (req.headers.host !== browserHost || req.headers.origin !== origin ||
      !/^\/ws(?:\?|$)/.test(req.url)) {
    socket.end("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n");
    return;
  }
  const target = upstream(req, apiPort);
  target.on("upgrade", (response, peer, buffered) => {
    const headers = response.rawHeaders.flatMap((name, index, values) =>
      index % 2 === 0 ? [`${name}: ${values[index + 1]}\r\n`] : []);
    socket.write(`HTTP/1.1 101 Switching Protocols\r\n${headers.join("")}\r\n`);
    if (buffered.length) socket.write(buffered);
    if (head.length) peer.write(head);
    peer.on("error", () => socket.destroy());
    peer.on("close", () => socket.destroy());
    socket.on("close", () => peer.destroy());
    socket.pipe(peer).pipe(socket);
  });
  target.on("response", (response) => {
    socket.end(`HTTP/1.1 ${response.statusCode} WebSocket rejected\r\nConnection: close\r\n\r\n`);
    response.resume();
  });
  target.on("error", () => socket.destroy());
  socket.on("error", () => target.destroy());
  socket.on("close", () => target.destroy());
  target.end();
});

gateway.listen(Number(port), "127.0.0.1");

setTimeout(() => process.exit(), Number(ttl) * 1000).unref();
setInterval(() => {
  if (parent && process.ppid !== Number(parent)) process.exit(1);
  const probe = connect({ host: ip, port: Number(port), servername: dns, rejectUnauthorized: false }, () => {
    console.error("Preview requires the daemon's HTTP tailnet bridge. HTTPS cannot serve the isolated IP origin.");
    process.exit(1);
  });
  probe.on("error", () => {}).setTimeout(1000, () => probe.destroy());
}, 2000).unref();
