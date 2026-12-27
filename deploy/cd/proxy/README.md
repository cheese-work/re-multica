# Hold proxy

A small Caddy proxy in front of the published API and web ports. While the containers are being replaced,
it keeps new requests waiting for up to 25 seconds instead of answering 502.

**It is off.** No workflow or Compose file starts it, its default ports are unused, and `cd-deploy.mjs`
uses it only when the host config names its state directory. The CD rehearsal is its only user.

## Try it next to a running stack

1. Create the state directory.

   ```sh
   export PROXY_STATE_DIR="$HOME/multica-proxy-state"
   mkdir -p "$PROXY_STATE_DIR"
   echo 127.0.0.1 > "$PROXY_STATE_DIR/upstream"
   ```

2. Start it from a shell on the host, never from a CI job, which could end it with the job.

   ```sh
   docker compose -f deploy/cd/proxy/docker-compose.yml up -d
   ```

3. Check both ports.

   ```sh
   curl -fsS http://127.0.0.1:18180/readyz
   curl -fsS http://127.0.0.1:13100/api/config
   ```

4. Set `HEALTH_URL` and `READY_URL` in the host config of `cd-deploy.mjs` to the backend's
   published loopback HTTP port (for example `http://127.0.0.1:8080/health` and
   `http://127.0.0.1:8080/readyz`). They must bypass both proxy listeners and public ingress.
   Then add `PROXY_STATE_DIR=<that directory>`. Each cutover holds requests while it replaces
   the containers. The CLI rejects health/readiness URLs that do not use that backend port,
   before pulling images, changing the marker or holding requests. Checking through the hold
   proxy would make both cutover and rollback wait for their own release.

`BACKEND_PORT` and `FRONTEND_PORT` are the published ports of the stack (default 8080 and 3000).
`PROXY_API_PORT` and `PROXY_WEB_PORT` change the ports of the proxy.

## Hold and release

`upstream` holds the address the proxy sends requests to: `127.0.0.1` serves, `127.0.0.2` holds. This works
only while the stack publishes its ports on `127.0.0.1`, not on every address.

`cd-deploy.mjs` holds just before it replaces the containers. It releases when the new release answers or
the attempt failed, and its verify step releases again. If the host or the runner died in between, release
by hand:

```sh
echo 127.0.0.1 > "$PROXY_STATE_DIR/upstream.tmp" && mv "$PROXY_STATE_DIR/upstream.tmp" "$PROXY_STATE_DIR/upstream"
```

The proxy does not send a request again once the container accepted it, unless it is a `GET`. Open
WebSockets survive a hold. They close when their container stops, and the clients reconnect.

## Before it takes live traffic

- Add `127.0.0.1/32` to `RATE_LIMIT_TRUSTED_PROXIES` and `MULTICA_TRUSTED_PROXIES` on the backend: the
  proxy is one more hop in `X-Forwarded-For`. Otherwise users can share one login rate limit.
- Keep the listeners on loopback. The proxy believes the `X-Forwarded-For` of whoever connects.

## Remove it

Remove `PROXY_STATE_DIR` from the host config, then:

```sh
docker compose -f deploy/cd/proxy/docker-compose.yml down
```
