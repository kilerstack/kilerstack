#!/bin/sh
# Remove the containers, network and volumes of ONE kilerstack instance.
# Usage: scripts/instance-clean.sh <instance>
# With KILERSTACK_LEGACY_NAMES=growbase it removes the gb-<instance>-* resources instead.
set -eu
inst="${1:?usage: instance-clean.sh <instance>}"
case "$inst" in *[!a-z0-9]*|"") echo "bad instance name" >&2; exit 1;; esac
prefix="ks-$inst-"
[ "${KILERSTACK_LEGACY_NAMES:-}" = "growbase" ] && prefix="gb-$inst-"
for c in $(docker ps -a --format '{{.Names}}' | grep "^$prefix" || true); do docker rm -f "$c" >/dev/null && echo "removed container $c"; done
for v in $(docker volume ls --format '{{.Name}}' | grep "^$prefix" || true); do docker volume rm -f "$v" >/dev/null && echo "removed volume $v"; done
for n in $(docker network ls --format '{{.Name}}' | grep "^$prefix" || true); do docker network rm "$n" >/dev/null && echo "removed network $n"; done
