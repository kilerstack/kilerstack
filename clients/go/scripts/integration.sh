#!/usr/bin/env bash
# Run the integration tests against a REAL local kilerstack server.
#
#   scripts/integration.sh          build, start, test, clean up
#   scripts/integration.sh up       start and print the env; leave it running
#   scripts/integration.sh down     stop and clean up what `up` started
#
# Needs Docker, Go, python3 and curl. Settings (env):
#   KILERSTACK_REPO         path of the kilerstack repo (default: three levels up from this script)
#   KILERSTACK_INSTANCE     instance name (default cligo)
#   KILERSTACK_PORT_RANGE   port range (default 57400-57599)
#   KILERSTACK_ITEST_DIR    work dir (default: a new temp dir; required for `down`)
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
repo="${KILERSTACK_REPO:-$(cd "$here/../.." && pwd)}"
inst="${KILERSTACK_INSTANCE:-cligo}"
range="${KILERSTACK_PORT_RANGE:-57400-57599}"
port="${range%-*}"
origin="http://127.0.0.1:$port"
mode="${1:-run}"
pass="itest-$(date +%s)"

if [ "$mode" = down ]; then work="${KILERSTACK_ITEST_DIR:?set KILERSTACK_ITEST_DIR}"; else work="${KILERSTACK_ITEST_DIR:-$(mktemp -d)}"; fi
mkdir -p "$work"

cleanup() {
  if [ -f "$work/server.pid" ]; then kill "$(cat "$work/server.pid")" 2>/dev/null || true; sleep 2; rm -f "$work/server.pid"; fi
  (cd "$repo" && sh scripts/instance-clean.sh "$inst" >/dev/null 2>&1) || true
}

if [ "$mode" = down ]; then cleanup; echo "stopped"; exit 0; fi

export KILERSTACK_INSTANCE="$inst" KILERSTACK_PORT_RANGE="$range" KILERSTACK_DATA_DIR="$work/data"
export KILERSTACK_AUTH=builtin KILERSTACK_REALTIME=builtin KILERSTACK_FUNCTIONS=builtin
export KILERSTACK_ADMIN_PASSWORD="$pass" KILERSTACK_URL_SCHEME=http

if [ "$mode" = run ]; then trap cleanup EXIT; fi

echo "building kilerstack from $repo"
(cd "$repo" && go build -o "$work/kilerstack" ./cmd/kilerstack)
"$work/kilerstack" serve >"$work/server.log" 2>&1 &
echo $! >"$work/server.pid"

echo "waiting for $origin (the first start pulls images and can take minutes)"
for _ in $(seq 1 600); do
  curl -sf -m 2 "$origin/healthz" >/dev/null 2>&1 && break
  kill -0 "$(cat "$work/server.pid")" 2>/dev/null || { echo "server exited"; tail -30 "$work/server.log"; exit 1; }
  sleep 1
done
curl -sf -m 2 "$origin/healthz" >/dev/null || { echo "server not healthy"; tail -30 "$work/server.log"; exit 1; }

# admin session -> token
jar="$work/cookies"
csrf="$(curl -s -c "$jar" -X POST "$origin/api/admin/login" -H 'content-type: application/json' -d "{\"password\":\"$pass\"}" | python3 -c 'import sys,json; print(json.load(sys.stdin)["csrf_token"])')"
api() { curl -s -b "$jar" -H "x-csrf-token: $csrf" -H 'content-type: application/json' "$@"; }
token="$(api -X POST "$origin/api/admin/tokens" -d '{"name":"itest"}' | python3 -c 'import sys,json; d=json.load(sys.stdin); print(d.get("token") or d.get("secret"))')"

ref="$(api -X POST "$origin/api/admin/projects?wait=true" -d '{"name":"clientgo"}' | python3 -c 'import sys,json; print(json.load(sys.stdin)["ref"])')"
keys="$(api "$origin/api/admin/projects/$ref/keys")"
anon="$(printf '%s' "$keys" | python3 -c 'import sys,json; print(json.load(sys.stdin)["anon_key"])')"
svc="$(printf '%s' "$keys" | python3 -c 'import sys,json; print(json.load(sys.stdin)["service_role_key"])')"

python3 - "$here/testdata/seed.sql" >"$work/seed.json" <<'PY'
import json, sys
print(json.dumps({"sql": open(sys.argv[1]).read(), "role": "postgres"}))
PY
res="$(api -X POST "$origin/api/admin/projects/$ref/sql/exec" -d @"$work/seed.json")"
echo "seed: $(printf '%s' "$res" | head -c 200)"

KILERSTACK_URL="$origin" KILERSTACK_TOKEN="$token" "$work/kilerstack" functions deploy "$ref" "$here/testdata/functions" >"$work/functions.log" 2>&1 \
  || { echo "functions deploy failed"; cat "$work/functions.log"; exit 1; }

export KILERSTACK_TEST_URL="$origin/p/$ref" KILERSTACK_TEST_ANON_KEY="$anon" KILERSTACK_TEST_SERVICE_KEY="$svc"

if [ "$mode" = up ]; then
  cat <<EOF
export KILERSTACK_ITEST_DIR=$work
export KILERSTACK_TEST_URL=$KILERSTACK_TEST_URL
export KILERSTACK_TEST_ANON_KEY=$anon
export KILERSTACK_TEST_SERVICE_KEY=$svc
EOF
  exit 0
fi

cd "$here"
go test -tags integration -count=1 -v ./... 2>&1 | tee "$work/integration.log"
exit "${PIPESTATUS[0]}"
