# --- Build stage ---
FROM golang:1.27.4-alpine AS modules

# Package sources. Override them to build behind a mirror.
ARG ALPINE_MIRROR=https://dl-cdn.alpinelinux.org/alpine
ARG GOPROXY=https://proxy.golang.org,direct

RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_MIRROR}|" /etc/apk/repositories && \
    apk add --no-cache git

WORKDIR /src

# Cache dependencies
COPY server/go.mod server/go.sum ./server/
RUN cd server && go mod download

# --- Compile stage ---
FROM modules AS builder

# Copy server source
COPY server/ ./server/

# The Go build cache and module cache are BuildKit cache mounts, so they persist
# across builds on the same builder even though changes to server/ sources or the
# VERSION build-arg invalidate this layer. The module mount is seeded from the
# download layer above: GHA layer caching in the release workflow does not save
# cache mounts, and a builder without the mount still gets every module from it.
#
# The CLI carries the release CLI's stamp (short main.commit plus main.buildCommit,
# see .goreleaser.yml); the server binaries keep the full commit. -X is a no-op for
# binaries that don't declare the variable.
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod,from=modules,source=/go/pkg/mod \
    cd server && short="$(printf %.7s "$COMMIT")" && \
    CGO_ENABLED=0 go build \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${short} -X main.buildCommit=${COMMIT} -X main.date=${DATE}" \
      -o bin/ ./cmd/multica && \
    CGO_ENABLED=0 go build \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o bin/ \
      ./cmd/server ./cmd/migrate ./cmd/maintenance \
      ./cmd/backfill_task_usage_hourly ./cmd/backfill_codex_usage_cache \
      ./cmd/agent_secrets ./cmd/rekey_secrets ./cmd/reset_two_factor

# With DAEMON_RELEASE_SOURCE (owner/repo) and a stamped VERSION, the image also
# carries the daemon release mirror for its own commit. Empty skips it.
ARG DAEMON_RELEASE_SOURCE=
COPY docker/daemon-mirror.sh /usr/local/bin/daemon-mirror.sh
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod,from=modules,source=/go/pkg/mod \
    mkdir -p /src/daemon-releases && \
    if [ -n "$DAEMON_RELEASE_SOURCE" ]; then cd server && \
      sh /usr/local/bin/daemon-mirror.sh /src/daemon-releases "$DAEMON_RELEASE_SOURCE" "$VERSION" "$COMMIT" "$DATE"; fi

# --- Runtime stage ---
FROM alpine:3.24

ARG ALPINE_MIRROR=https://dl-cdn.alpinelinux.org/alpine
RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_MIRROR}|" /etc/apk/repositories && \
    apk add --no-cache ca-certificates tzdata

WORKDIR /app

RUN apk add --no-cache git

COPY --from=builder /src/server/bin/server .
COPY --from=builder /src/server/bin/multica .
COPY --from=builder /src/server/bin/migrate .
COPY --from=builder /src/server/bin/maintenance .
COPY --from=builder /src/server/bin/backfill_task_usage_hourly .
COPY --from=builder /src/server/bin/backfill_codex_usage_cache .
COPY --from=builder /src/server/bin/agent_secrets .
COPY --from=builder /src/server/bin/rekey_secrets .
COPY --from=builder /src/server/bin/reset_two_factor .
COPY server/migrations/ ./migrations/
COPY LICENSE NOTICE ./
# /app is the server root (/app/server is the server binary), so the ee
# LICENSE sits at ee/LICENSE, as it does under server/ in the repository.
COPY server/ee/LICENSE ./ee/LICENSE
COPY --from=builder /src/daemon-releases ./daemon-releases/
# Both stay empty without the build arg, which leaves the mirror unconfigured.
ARG DAEMON_RELEASE_SOURCE=
ENV MULTICA_DAEMON_RELEASE_SOURCE=${DAEMON_RELEASE_SOURCE} \
    MULTICA_DAEMON_RELEASE_MIRROR_DIR=${DAEMON_RELEASE_SOURCE:+/app/daemon-releases}
COPY docker/entrypoint.sh .
RUN sed -i 's/\r$//' entrypoint.sh && chmod +x entrypoint.sh

EXPOSE 8080

ENTRYPOINT ["./entrypoint.sh"]
