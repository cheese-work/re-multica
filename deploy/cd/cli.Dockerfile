# Linux amd64 CLI/daemon for cd-qualification.yml, stamped like .goreleaser.yml.
# GO_IMAGE comes from the stock Dockerfile so both use one toolchain.
ARG GO_IMAGE
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY server/go.mod server/go.sum ./server/
RUN cd server && go mod download
COPY server/ ./server/
ARG VERSION
ARG COMMIT
ARG DATE
RUN test -n "$VERSION" && test "${#COMMIT}" -eq 40 && test -n "$DATE" && \
    cd server && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=$(echo "$COMMIT" | cut -c1-7) -X main.buildCommit=${COMMIT} -X main.date=${DATE}" \
      -o /out/multica ./cmd/multica

FROM scratch
COPY --from=build /out/multica /multica
