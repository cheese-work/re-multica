# Hold proxy

A small Caddy proxy in front of the API and web containers. While a container is being replaced, it
keeps new requests waiting for up to 25 seconds instead of answering 502.

**It is off.** No workflow or Compose file starts it, its default ports are unused, and `cd-deploy.mjs`
does not know about it yet. The CD rehearsal is its only user.

## Try it next to a running stack

1. Create the state directory. Each file names the container that gets the requests.

   ```sh
   export PROXY_STATE_DIR="$HOME/multica-proxy-state"
   mkdir -p "$PROXY_STATE_DIR"
   echo backend > "$PROXY_STATE_DIR/api"
   echo frontend > "$PROXY_STATE_DIR/web"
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

`PROXY_NETWORK` is the network of the running stack (default `multica_default`). `PROXY_API_PORT` and
`PROXY_WEB_PORT` change the loopback ports.

## Hold and release

Replace the file by rename, so that the proxy never reads half of it:

```sh
switch() { echo "$2" > "$PROXY_STATE_DIR/$1.tmp" && mv "$PROXY_STATE_DIR/$1.tmp" "$PROXY_STATE_DIR/$1"; }
switch api 127.0.0.1   # hold: the proxy itself refuses this port, so requests wait
switch api backend     # release: waiting requests go through
```

Hold **before** stopping a container and give running requests time to finish. Without the hold,
requests still wait once the container is gone, but one that arrives while it shuts down can fail.
The proxy does not send a request again once the container accepted it, unless it is a `GET`.

Open WebSockets survive a hold. They close when their container stops, and the clients reconnect.

## Before it takes live traffic

- Set `RATE_LIMIT_TRUSTED_PROXIES` and `MULTICA_TRUSTED_PROXIES` on the backend to the subnet of the
  stack network. Otherwise every user shares the proxy's address, and with it one login rate limit.
- Set `REMOTE_API_URL=http://proxy:8180` on the web container, so that API calls passing through web
  wait too.
- Keep the published ports on loopback. The proxy believes the `X-Forwarded-For` of whoever connects.

## Remove it

```sh
docker compose -f deploy/cd/proxy/docker-compose.yml down
```
