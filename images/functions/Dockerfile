# kilerstack Edge Functions runtime: plain Deno (MIT) + the kilerstack-fnd supervisor.
# Build from the repository root:
#   docker build -f images/functions/Dockerfile -t ghcr.io/kilerstack/functions:<tag> .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
# go.mod replaces the auth module with the local fork; go needs its go.mod to resolve the graph.
COPY third_party/auth/go.mod third_party/auth/go.sum ./third_party/auth/
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY edge ./edge
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/kilerstack-fnd ./cmd/kilerstack-fnd

# Deno stays pinned: change it only together with an e2e run in both modes.
FROM denoland/deno:debian-2.5.6
LABEL org.opencontainers.image.source="https://github.com/kilerstack/kilerstack" \
      org.opencontainers.image.description="kilerstack Edge Functions runtime (Deno + supervisor)" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/kilerstack-fnd /usr/local/bin/kilerstack-fnd
# The module cache is a volume: the deno user must own it.
RUN mkdir -p /deno-dir /run/fnd && chown deno:deno /deno-dir /run/fnd
USER deno
ENV DENO_DIR=/deno-dir DENO_NO_UPDATE_CHECK=1
EXPOSE 9000
ENTRYPOINT ["/usr/local/bin/kilerstack-fnd"]
