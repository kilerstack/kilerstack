#!/usr/bin/env bash
# Run the integration tests against a real kilerstack server.
#
#   scripts/it.sh                      build ../../bin/kilerstack, start a server, run, clean up
#   KILERSTACK_IT_BIN=/path/kilerstack scripts/it.sh     use this binary
#   KILERSTACK_IT_URL=... KILERSTACK_IT_ANON_KEY=... KILERSTACK_IT_SERVICE_KEY=... ./gradlew integrationTest
#                                      use a project you already have (the schema of it/schema.sql must exist)
#
# The server runs with the builtin components (no extra containers except Postgres and PostgREST).
# Docker must run. Set KILERSTACK_IT_PORT_RANGE and KILERSTACK_IT_INSTANCE when the defaults are taken.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
repo="$(cd "$here/../.." && pwd)"
bin="${KILERSTACK_IT_BIN:-$repo/bin/kilerstack}"
export KILERSTACK_INSTANCE="${KILERSTACK_IT_INSTANCE:-clikt}"
export KILERSTACK_PORT_RANGE="${KILERSTACK_IT_PORT_RANGE:-58000-58199}"
export KILERSTACK_AUTH=builtin KILERSTACK_REALTIME=builtin KILERSTACK_FUNCTIONS=builtin
export KILERSTACK_BASE_DOMAIN=gb.test KILERSTACK_URL_SCHEME=http
first="${KILERSTACK_PORT_RANGE%-*}"
origin="http://127.0.0.1:$first"
log="$(mktemp -t kilerstack-it.XXXXXX)"
pid=""

cleanup() {
  [ -n "$pid" ] && kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null || true
  [ -x "$repo/scripts/instance-clean.sh" ] && (cd "$repo" && sh scripts/instance-clean.sh "$KILERSTACK_INSTANCE" >/dev/null 2>&1) || true
  rm -f "$log"
}
trap cleanup EXIT

if [ ! -x "$bin" ]; then
  (cd "$repo" && go build -o "$bin" ./cmd/kilerstack)
fi

(cd "$repo" && exec "$bin" serve >"$log" 2>&1) &
pid=$!
for _ in $(seq 120); do
  curl -sf -m 2 "$origin/healthz" >/dev/null && break
  kill -0 "$pid" 2>/dev/null || { echo "server exited:"; cat "$log"; exit 1; }
  sleep 2
done
curl -sf -m 2 "$origin/healthz" >/dev/null || { echo "server not healthy"; cat "$log"; exit 1; }

token="$(cd "$repo" && "$bin" token create kotlin-it | tail -1)"
export KILERSTACK_URL="$origin" KILERSTACK_TOKEN="$token"
proj="$(curl -sf -X POST "$origin/api/admin/projects?wait=true" -H "Authorization: Bearer $token" -H 'content-type: application/json' -d '{"name":"kotlin-it"}')"
ref="$(printf '%s' "$proj" | sed -n 's/.*"ref":"\([a-z0-9]*\)".*/\1/p')"
keys="$(curl -sf "$origin/api/admin/projects/$ref/keys" -H "Authorization: Bearer $token")"
anon="$(printf '%s' "$keys" | sed -n 's/.*"anon_key":"\([^"]*\)".*/\1/p')"
service="$(printf '%s' "$keys" | sed -n 's/.*"service_role_key":"\([^"]*\)".*/\1/p')"

"$bin" db push "$ref" "$here/it/schema.sql" >/dev/null
"$bin" functions deploy "$ref" "$here/it/functions" >/dev/null

export KILERSTACK_IT_URL="$origin/p/$ref" KILERSTACK_IT_ANON_KEY="$anon" KILERSTACK_IT_SERVICE_KEY="$service"
cd "$here"
./gradlew integrationTest --no-daemon "$@"
