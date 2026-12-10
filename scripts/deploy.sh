#!/usr/bin/env bash
# Build the linux/arm64 binary, copy it to the server and restart kilerstack.
# Project containers keep running; the gateway is down for a few seconds.
#
#   scripts/deploy.sh
#
# Settings (env, or the file .deploy.env in the repo root, which git ignores):
#   KILERSTACK_DEPLOY_HOST  ssh target, for example root@10.0.0.5
#   KILERSTACK_DEPLOY_KEY   ssh private key file
#   KILERSTACK_DEPLOY_SERVICE  systemd unit to restart (default kilerstack)
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
[ -f "$root/.deploy.env" ] && . "$root/.deploy.env"
host="${KILERSTACK_DEPLOY_HOST:?set KILERSTACK_DEPLOY_HOST (env or .deploy.env)}"
key="${KILERSTACK_DEPLOY_KEY:?set KILERSTACK_DEPLOY_KEY (env or .deploy.env)}"
svc="${KILERSTACK_DEPLOY_SERVICE:-kilerstack}"
case "$svc" in *[!a-z0-9_-]*|"") echo "bad KILERSTACK_DEPLOY_SERVICE" >&2; exit 1;; esac
out="$(mktemp -d)/kilerstack"
ssh_opts=(-i "$key" -o BatchMode=yes)

cd "$root"
go vet ./...
ver="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X github.com/kilerstack/kilerstack/internal/buildinfo.version=$ver" -o "$out" ./cmd/kilerstack

scp -q "${ssh_opts[@]}" "$out" "$host:/usr/local/bin/kilerstack.new"
ssh "${ssh_opts[@]}" "$host" SVC="$svc" sh -s <<'REMOTE'
  set -e
  chmod 755 /usr/local/bin/kilerstack.new
  [ -f /usr/local/bin/kilerstack ] && cp /usr/local/bin/kilerstack /usr/local/bin/kilerstack.prev
  mv /usr/local/bin/kilerstack.new /usr/local/bin/kilerstack
  systemctl restart "$SVC"
  for i in $(seq 30); do curl -sf -m 2 127.0.0.1:8000/healthz >/dev/null && break; sleep 2; done
  curl -sf -m 2 127.0.0.1:8000/healthz >/dev/null && echo "kilerstack is up" || { echo "kilerstack did not come up"; journalctl -u "$SVC" -n 20 --no-pager; exit 1; }
REMOTE
rm -rf "$(dirname "$out")"
