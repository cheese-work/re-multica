# Linux amd64 CLI/daemon for cd-qualification.yml, stamped like .goreleaser.yml (no
# -trimpath: Go then omits -ldflags from the build metadata that is verified), plus
# `go version -m` linker records for it and for the server binary in SERVER_IMAGE.
# GO_IMAGE comes from the stock Dockerfile so both use one toolchain.
ARG GO_IMAGE SERVER_IMAGE
FROM ${SERVER_IMAGE} AS server

FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY server/go.mod server/go.sum ./server/
RUN cd server && go mod download
COPY server/ ./server/
ARG VERSION COMMIT DATE
RUN test -n "$VERSION" && test "${#COMMIT}" -eq 40 && test -n "$DATE" && \
    cd server && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=$(echo "$COMMIT" | cut -c1-7) -X main.buildCommit=${COMMIT} -X main.date=${DATE}" \
      -o /out/multica ./cmd/multica
COPY --from=server /app/server /out/server
RUN go version -m /out/multica > /out/multica.buildinfo && go version -m /out/server > /out/server.buildinfo

FROM scratch
COPY --from=build /out/ /
