#!/bin/sh
# Smoke test for a kilerstack Postgres image: start it, wait for the init, check the
# roles, schemas and extensions, then remove the container.
# Usage: scripts/postgres-image-smoke.sh <image> [container-name]
# Local use: name the container ks-<your instance>-smoke. It publishes no port.
set -eu
image="${1:?usage: postgres-image-smoke.sh <image> [container-name]}"
name="${2:-ks-smoke-postgres}"
cleanup() { docker rm -f "$name" >/dev/null 2>&1 || true; }
trap cleanup EXIT
cleanup

docker run -d --name "$name" -e POSTGRES_PASSWORD=smoke-test-pw "$image" >/dev/null
psql() { docker exec -e PGOPTIONS= "$name" psql -U supabase_admin -d "${DB:-postgres}" -v ON_ERROR_STOP=1 -Atq "$@"; }

# The entrypoint restarts Postgres after the init: wait for the second "ready" line.
i=0
while :; do
	n=$(docker logs "$name" 2>&1 | grep -c "database system is ready to accept connections" || true)
	if [ "$n" -ge 2 ] && psql -c "select 1" >/dev/null 2>&1; then break; fi
	i=$((i + 1))
	[ "$i" -gt 120 ] && { echo "postgres did not start"; docker logs "$name" 2>&1 | tail -20; exit 1; }
	sleep 1
done

fail=0
check() { # description, sql, expected
	got=$(psql -c "$2" 2>&1) || got="ERROR: $got"
	if [ "$got" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: got '$got', want '$3'"; fail=1; fi
}

check "version" "select current_setting('server_version_num')::int / 10000" "17"
check "wal_level" "show wal_level" "logical"
check "preload" "show shared_preload_libraries" "pg_stat_statements, pgaudit, auto_explain"
check "output plugins" "show output_plugin_libraries" "pgoutput, test_decoding, wal2json"
check "wal2json slot" "select count(*) from pg_create_logical_replication_slot('smoke_w2j', 'wal2json'); select pg_drop_replication_slot('smoke_w2j')" "1"
check "base roles" "select count(*) from pg_roles where rolname in ('anon','authenticated','service_role','authenticator','supabase_auth_admin','supabase_storage_admin','supabase_realtime_admin','supabase_admin','postgres','dashboard_user')" "10"
check "postgres is not a superuser" "select rolsuper from pg_roles where rolname = 'postgres'" "f"
check "service_role bypasses RLS" "select rolbypassrls from pg_roles where rolname = 'service_role'" "t"
check "schemas" "select string_agg(nspname, ',' order by nspname) from pg_namespace where nspname in ('auth','extensions','storage','realtime','graphql_public')" "auth,extensions,graphql_public,realtime,storage"
check "base extensions" "select string_agg(extname, ',' order by extname) from pg_extension where extname in ('pgcrypto','uuid-ossp','pg_stat_statements')" "pg_stat_statements,pgcrypto,uuid-ossp"
check "realtime publication" "select count(*) from pg_publication where pubname = 'supabase_realtime'" "1"
check "auth tables" "select count(*) from pg_tables where schemaname = 'auth'" "5"
check "safeupdate for authenticator" "select rolconfig::text from pg_roles where rolname = 'authenticator'" "{session_preload_libraries=safeupdate,statement_timeout=8s,lock_timeout=8s}"

for ext in vector postgis pgjwt pg_trgm hypopg pgtap plpgsql_check pgaudit rum pg_partman pg_repack http hstore ltree citext btree_gin; do
	check "create extension $ext" "create extension if not exists \"$ext\" with schema extensions; select extversion is not null from pg_extension where extname = '$ext'" "t"
done
# These two pick their own schema.
for ext in pg_graphql postgis_topology; do
	check "create extension $ext" "create extension if not exists \"$ext\"; select extversion is not null from pg_extension where extname = '$ext'" "t"
done
check "pgjwt sign and verify" "select (extensions.verify(extensions.sign('{\"a\":1}', 'secret'), 'secret')).valid" "t"
check "vector distance" "select '[1,0,0]'::extensions.vector <=> '[0,1,0]'::extensions.vector" "1"
check "postgis point" "select extensions.st_astext(extensions.st_makepoint(1, 2))" "POINT(1 2)"
check "graphql query" "select graphql_public.graphql(query := '{ __typename }')::text" '{"data": {"__typename": "Query"}}'

# The base layer must be safe to run again on a ready cluster.
docker cp "$(dirname "$0")/../internal/bootstrap/sql/image_base.sql" "$name:/tmp/image_base.sql"
if psql -f /tmp/image_base.sql >/dev/null 2>&1; then echo "ok   base layer runs twice"; else echo "FAIL base layer runs twice"; fail=1; fi

exit $fail
