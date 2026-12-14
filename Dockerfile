# kilerstack server image: the panel, the gateway and the admin API in one static binary,
# plus the docker CLI client. The server starts Postgres and the project containers
# through the Docker socket, so compose.yaml mounts the socket and runs it as root.
#
#   docker build -t kilerstack:local .
#   docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/kilerstack/kilerstack:<tag> .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
# go.mod replaces the auth module with the local fork; go needs its go.mod to resolve the graph.
COPY third_party/auth/go.mod third_party/auth/go.sum ./third_party/auth/
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY edge ./edge
COPY plugins ./plugins
COPY third_party ./third_party
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/kilerstack ./cmd/kilerstack

# docker:cli is Alpine with the docker client (and CA certificates).
FROM docker:29-cli
LABEL org.opencontainers.image.source="https://github.com/kilerstack/kilerstack" \
      org.opencontainers.image.description="kilerstack: many Supabase-compatible projects on one server" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/kilerstack /usr/local/bin/kilerstack
# Root on purpose: the docker socket is root-owned, and the data dir is 0700.
# The docker:cli entrypoint is replaced; the CLI subcommands work with `docker compose exec kilerstack kilerstack ...`.
ENTRYPOINT ["/usr/local/bin/kilerstack"]
CMD ["serve"]
