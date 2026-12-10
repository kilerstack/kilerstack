#!/usr/bin/env bash
# Smoke test of compose.yaml: one `docker compose up`, then a real project, sign-up, REST and a function.
# It uses its own compose project, instance and port range, and removes everything at the end.
#
#   scripts/compose-test.sh              # uses ports 55000-55199
#   KEEP=1 scripts/compose-test.sh       # leave the stack running when the test ends
#   PORT_START=56000 scripts/compose-test.sh
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

port="${PORT_START:-55000}"
export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-kscomptest}"
export KILERSTACK_INSTANCE="${KILERSTACK_INSTANCE:-cmptest}"
export KILERSTACK_PORT_RANGE="$port-$((port + 199))"
export KILERSTACK_LISTEN="127.0.0.1:$port"
export KILERSTACK_ENV_FILE=/dev/null
# The data dir must exist on the Docker host at this exact path (the container mounts it at the same path).
tmp="$(mktemp -d /tmp/kscomptest.XXXXXX)"
tmp="$(cd "$tmp" && pwd -P)"
export KILERSTACK_DATA_DIR="$tmp/data"
# Test files live under the data dir: only that path is mounted in the container.
fns="$KILERSTACK_DATA_DIR/_smoke-fns"
mkdir -p "$fns"

dc() { docker compose --env-file /dev/null "$@"; }
say() { printf '\n== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
ks() { dc exec -T kilerstack kilerstack "$@"; }
# wget inside the container: it shares the host network, so 127.0.0.1 is the host.
get() { dc exec -T kilerstack wget -q -O - "$@"; }

cleanup() {
  code=$?
  if [ "${KEEP:-}" = 1 ] && [ "$code" = 0 ]; then
    echo "KEEP=1: stack left running (project $COMPOSE_PROJECT_NAME, data $KILERSTACK_DATA_DIR)"
    return
  fi
  say "cleanup"
  dc logs --tail 40 kilerstack 2>&1 | sed 's/^/  log: /' | tail -40 || true
  dc down -v --remove-orphans >/dev/null 2>&1 || true
  sh scripts/instance-clean.sh "$KILERSTACK_INSTANCE" >/dev/null 2>&1 || true
  # Files written by the container may belong to root: remove them from inside a container.
  docker run --rm -v "$tmp:/work" alpine sh -c 'rm -rf /work/data' >/dev/null 2>&1 || true
  rm -rf "$tmp" 2>/dev/null || true
  docker image rm kilerstack:local >/dev/null 2>&1 || true
  exit "$code"
}
trap cleanup EXIT

say "up (first run builds the server and the functions image)"
dc up -d --build --wait --wait-timeout 900

say "healthz"
get "http://$KILERSTACK_LISTEN/healthz"; echo

say "containers"
docker ps --filter "name=^ks-$KILERSTACK_INSTANCE-" --format '  {{.Names}} {{.Status}}'
docker ps --filter "name=^ks-$KILERSTACK_INSTANCE-db$" -q | grep -q . || fail "Postgres container is not running"

say "create a project"
out="$(ks project create smoke --json)"
ref="$(printf '%s' "$out" | python3 -c 'import sys,json; print(json.load(sys.stdin)["ref"])')"
[ -n "$ref" ] || fail "no ref in: $out"
echo "  ref $ref"
keys="$(ks project keys "$ref" --secret --json)"
anon="$(printf '%s' "$keys" | python3 -c 'import sys,json; d=json.load(sys.stdin); print(d.get("anon_key") or d.get("anon"))')"
[ -n "$anon" ] && [ "$anon" != None ] || fail "no anon key in: $keys"
base="http://$KILERSTACK_LISTEN/p/$ref"

say "REST answers with the anon key"
get --header "apikey: $anon" "$base/rest/v1/" | head -c 120; echo

say "sign up and sign in"
email="smoke-$$@example.com"
body="{\"email\":\"$email\",\"password\":\"a-long-test-password-1\"}"
resp="$(get --header "apikey: $anon" --header 'Content-Type: application/json' --post-data "$body" "$base/auth/v1/signup")"
printf '%s' "$resp" | grep -q "$email" || fail "sign-up answer has no user: $resp"
resp="$(get --header "apikey: $anon" --header 'Content-Type: application/json' --post-data "$body" "$base/auth/v1/token?grant_type=password")"
printf '%s' "$resp" | grep -q '"access_token"' || fail "sign-in gave no access_token: $resp"
echo "  signed in as $email"

say "deploy a function that calls its own project from inside the runtime"
cat > "$fns/selfcall.ts" <<'TS'
Deno.serve(async () => {
  const r = await fetch(`${Deno.env.get('SUPABASE_URL')}/rest/v1/`, {
    headers: { apikey: Deno.env.get('SUPABASE_ANON_KEY')! },
  })
  return new Response(JSON.stringify({ status: r.status }), { headers: { 'content-type': 'application/json' } })
})
TS
chmod -R a+rX "$fns"
ks functions deploy "$ref" "$fns" --no-verify-jwt selfcall
resp=""
for _ in 1 2 3 4 5 6 7 8 9 10; do
  resp="$(get --header "apikey: $anon" "$base/functions/v1/selfcall" 2>&1 || true)"
  case "$resp" in *'"status":200'*) break;; esac
  sleep 3
done
printf '%s' "$resp" | grep -q '"status":200' || fail "function did not reach the gateway from its container: '$resp'"
echo "  $resp"

say "panel login page answers"
get "http://$KILERSTACK_LISTEN/" >/dev/null || fail "panel does not answer"

say "restart keeps the data"
dc restart kilerstack >/dev/null
for _ in $(seq 1 40); do get "http://$KILERSTACK_LISTEN/healthz" >/dev/null 2>&1 && break; sleep 3; done
ks project list | grep -q "$ref" || fail "project is gone after a restart"

say "PASS"
