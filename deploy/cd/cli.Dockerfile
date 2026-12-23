# Extracts the Linux amd64 CLI/daemon and the server binary that SERVER_IMAGE already
# compiled, for cd-qualification.yml, with `go version -m` linker records for both.
# Nothing is compiled here. GO_IMAGE comes from the stock Dockerfile so one toolchain
# writes and reads the records.
ARG GO_IMAGE SERVER_IMAGE
FROM ${SERVER_IMAGE} AS server

FROM ${GO_IMAGE} AS record
COPY --from=server /app/multica /app/server /out/
RUN cd /out && go version -m multica > multica.buildinfo && go version -m server > server.buildinfo

FROM scratch
COPY --from=record /out/ /
