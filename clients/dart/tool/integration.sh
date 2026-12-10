#!/usr/bin/env bash
# Run the integration tests against a running kilerstack server.
#
# It makes a temporary project (schema, function, keys), runs `dart test -t integration`, and deletes the project.
#
#   KILERSTACK_ORIGIN=http://127.0.0.1:8000 \
#   KILERSTACK_ADMIN_PASSWORD=... \
#   KILERSTACK_DB_CONTAINER=ks-dev-db \
#   KILERSTACK_BIN=../../bin/kilerstack \
#   tool/integration.sh
#
# KILERSTACK_ORIGIN       how this script reaches the server
# KILERSTACK_TEST_ORIGIN  how the Dart tests reach it (default: the same). Without a local Dart SDK the
#                         tests run in the `dart` Docker image and the default is http://host.docker.internal:<port>.
# The server needs KILERSTACK_AUTH, KILERSTACK_REALTIME and KILERSTACK_FUNCTIONS set to builtin, or the
# container modes with Docker available to the server.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
origin="${KILERSTACK_ORIGIN:?set KILERSTACK_ORIGIN}"
pass="${KILERSTACK_ADMIN_PASSWORD:?set KILERSTACK_ADMIN_PASSWORD}"
db="${KILERSTACK_DB_CONTAINER:?set KILERSTACK_DB_CONTAINER}"
bin="${KILERSTACK_BIN:?set KILERSTACK_BIN (the kilerstack binary, for functions deploy)}"
jar="$(mktemp)"
ref=""

cleanup() {
  if [ -n "$ref" ] && [ -n "${KILERSTACK_KEEP_PROJECT:-}" ]; then
    echo "kept project $ref: KILERSTACK_TEST_URL=$origin/p/$ref KILERSTACK_TEST_ANON=$anon KILERSTACK_TEST_SERVICE=$service" >&2
  elif [ -n "$ref" ]; then
    curl -fsS -b "$jar" -H "x-csrf-token: $csrf" -X DELETE "$origin/api/admin/projects/$ref?confirm=$ref" >/dev/null || true
  fi
  rm -f "$jar"
}
trap cleanup EXIT

login="$(curl -fsS -c "$jar" -H 'content-type: application/json' -d "{\"password\":\"$pass\"}" "$origin/api/admin/login")"
csrf="$(printf '%s' "$login" | python3 -c 'import json,sys; print(json.load(sys.stdin)["csrf_token"])')"
api() { curl -fsS -b "$jar" -H "x-csrf-token: $csrf" -H 'content-type: application/json' "$@"; }

created="$(api -X POST "$origin/api/admin/projects?wait=true" -d "{\"name\":\"dart-it-$(date +%s)\"}")"
ref="$(printf '%s' "$created" | python3 -c 'import json,sys; print(json.load(sys.stdin)["ref"])')"
keys="$(api "$origin/api/admin/projects/$ref/keys")"
anon="$(printf '%s' "$keys" | python3 -c 'import json,sys; print(json.load(sys.stdin)["anon_key"])')"
service="$(printf '%s' "$keys" | python3 -c 'import json,sys; print(json.load(sys.stdin)["service_role_key"])')"

docker exec -i "$db" psql -U supabase_admin -d "p_$ref" -v ON_ERROR_STOP=1 -q <<'SQL'
create table public.items (
  id serial primary key,
  name text not null,
  owner uuid default auth.uid(),
  tags text[] default '{}',
  meta jsonb default '{}',
  created_at timestamptz default now()
);
alter table public.items enable row level security;
create policy items_read on public.items for select using (true);
create policy items_write on public.items for all to authenticated using (owner = auth.uid()) with check (owner = auth.uid());
grant all on public.items to anon, authenticated, service_role;
grant usage, select on sequence public.items_id_seq to anon, authenticated, service_role;
create function public.add(a int, b int) returns int language sql as 'select a + b';
grant execute on function public.add(int, int) to anon, authenticated, service_role;
alter publication supabase_realtime add table public.items;
notify pgrst, 'reload schema';
SQL
sleep 1

KILERSTACK_ADMIN_PASSWORD="$pass" KILERSTACK_URL="$origin" "$bin" functions deploy "$ref" "$here/test/fixtures/functions" >/dev/null

if command -v dart >/dev/null 2>&1; then
  test_origin="${KILERSTACK_TEST_ORIGIN:-$origin}"
  cd "$here"
  KILERSTACK_TEST_URL="$test_origin/p/$ref" KILERSTACK_TEST_ANON="$anon" KILERSTACK_TEST_SERVICE="$service" \
    dart test -t integration "$@"
else
  port="${origin##*:}"
  test_origin="${KILERSTACK_TEST_ORIGIN:-http://host.docker.internal:$port}"
  docker run --rm --add-host host.docker.internal:host-gateway \
    -v "$here":/app -v dartpub:/root/.pub-cache -w /app \
    -e KILERSTACK_TEST_URL="$test_origin/p/$ref" -e KILERSTACK_TEST_ANON="$anon" -e KILERSTACK_TEST_SERVICE="$service" \
    dart:stable sh -c 'dart pub get >/dev/null && dart test -t integration "$@"' sh "$@"
fi
