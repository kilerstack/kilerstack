#!/bin/sh
# Runs once, when docker-entrypoint.sh initialises an empty data directory.
# Creates the roles and schemas that a Supabase-style project needs, then sets
# the login role passwords to POSTGRES_PASSWORD (kilerstack sets its own later).
#
# The same SQL file ships in internal/bootstrap/sql/image_base.sql; kilerstack
# also applies it when the roles are missing, so a plain image works too.
set -eu

PSQL="psql -q -v ON_ERROR_STOP=1 --no-psqlrc --username $POSTGRES_USER --dbname postgres"

echo "kilerstack: base layer"
$PSQL -f /usr/share/kilerstack/image_base.sql

# Role passwords go in through a psql variable and never reach the server log.
$PSQL -v pw="$POSTGRES_PASSWORD" <<'EOSQL'
set log_statement = 'none';
set log_min_error_statement = 'panic';
alter role postgres with password :'pw';
alter role authenticator with password :'pw';
alter role supabase_auth_admin with password :'pw';
alter role supabase_storage_admin with password :'pw';
EOSQL
