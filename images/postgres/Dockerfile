# kilerstack Postgres image: the official Postgres 17 (Debian) plus the extensions
# that Supabase projects use, and the roles and schemas that kilerstack needs.
#
# Build from the repository root (the base layer SQL lives in internal/bootstrap):
#   docker build -f images/postgres/Dockerfile -t ghcr.io/kilerstack/postgres:dev .
#
# Use it: KILERSTACK_POSTGRES_IMAGE=ghcr.io/kilerstack/postgres:<tag> when you create
# an instance. Extension list and reasons: images/postgres/README.md.
ARG POSTGRES_BASE=postgres:17.12-trixie

# Build stage: pg-safeupdate (ISC licence, github.com/eradman/pg-safeupdate). PostgREST
# sessions load it, so an UPDATE or DELETE without WHERE is refused, as on Supabase cloud.
FROM ${POSTGRES_BASE} AS safeupdate
ARG PG_SAFEUPDATE_VERSION=1.7
ARG PG_SAFEUPDATE_SHA256=456aa0ceffc412292c41d88aad7c91ada33fb4af05f355ba78e5bcf2cdf56377
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends build-essential ca-certificates curl postgresql-server-dev-${PG_MAJOR}; \
    curl -fsSL -o /tmp/safeupdate.tar.gz "https://github.com/eradman/pg-safeupdate/archive/refs/tags/${PG_SAFEUPDATE_VERSION}.tar.gz"; \
    echo "${PG_SAFEUPDATE_SHA256}  /tmp/safeupdate.tar.gz" | sha256sum -c -; \
    mkdir /tmp/src; tar -xzf /tmp/safeupdate.tar.gz -C /tmp/src --strip-components=1; \
    make -C /tmp/src; \
    install -D -m 0755 /tmp/src/safeupdate.so /out/safeupdate.so; \
    install -D -m 0644 /tmp/src/LICENSE /out/LICENSE

FROM ${POSTGRES_BASE}

ARG TARGETARCH
ARG PG_GRAPHQL_VERSION=1.6.3
# sha256 of pg_graphql-v${PG_GRAPHQL_VERSION}-pg17-<arch>-linux-gnu.deb (github.com/supabase/pg_graphql, Apache-2.0)
ARG PG_GRAPHQL_SHA256_AMD64=e827939c60bd1e0b861bf30206d04a274e354b1f8942d36fe4b7cd8889f4dc84
ARG PG_GRAPHQL_SHA256_ARM64=fedcd9e774015d5f3c886e5e5bee07bdf1b41e6384b7db8e6c92c88988f7ac73

LABEL org.opencontainers.image.title="kilerstack postgres" \
      org.opencontainers.image.description="Postgres 17 with pgvector, PostGIS and the Supabase-style roles and schemas for kilerstack" \
      org.opencontainers.image.source="https://github.com/kilerstack/kilerstack" \
      org.opencontainers.image.licenses="Apache-2.0 AND PostgreSQL AND MIT"

# Extensions from the PGDG apt repository that the base image already uses.
# contrib (pg_trgm, pgcrypto, uuid-ossp, hstore, ltree, citext, btree_*, postgres_fdw,
# dblink, pg_stat_statements, pg_buffercache, pgstattuple, unaccent, ...) is part of
# the postgresql-17 package.
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
        postgresql-${PG_MAJOR}-pgvector \
        postgresql-${PG_MAJOR}-postgis-3 \
        postgresql-${PG_MAJOR}-postgis-3-scripts \
        postgresql-${PG_MAJOR}-pgrouting \
        postgresql-${PG_MAJOR}-pgaudit \
        postgresql-${PG_MAJOR}-plpgsql-check \
        postgresql-${PG_MAJOR}-hypopg \
        postgresql-${PG_MAJOR}-rum \
        postgresql-${PG_MAJOR}-pgtap \
        postgresql-${PG_MAJOR}-partman \
        postgresql-${PG_MAJOR}-repack \
        postgresql-${PG_MAJOR}-http \
        postgresql-${PG_MAJOR}-wal2json \
        ca-certificates curl zstd; \
    \
    # pg_graphql: the release .deb of the project, checked against a pinned hash.
    case "${TARGETARCH}" in \
        amd64) arch=amd64; sum="${PG_GRAPHQL_SHA256_AMD64}" ;; \
        arm64) arch=arm64; sum="${PG_GRAPHQL_SHA256_ARM64}" ;; \
        *) echo "unsupported architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/pg_graphql.deb \
        "https://github.com/supabase/pg_graphql/releases/download/v${PG_GRAPHQL_VERSION}/pg_graphql-v${PG_GRAPHQL_VERSION}-pg17-${arch}-linux-gnu.deb"; \
    echo "${sum}  /tmp/pg_graphql.deb" | sha256sum -c -; \
    dpkg -i /tmp/pg_graphql.deb; \
    rm -f /tmp/pg_graphql.deb; \
    \
    apt-get purge -y --auto-remove curl zstd; \
    rm -rf /var/lib/apt/lists/* /var/cache/apt/* /usr/share/man/* /usr/share/info/*

# pg-safeupdate library (loaded per session by the authenticator role, see the base layer).
COPY --from=safeupdate /out/safeupdate.so /usr/lib/postgresql/${PG_MAJOR}/lib/safeupdate.so
COPY --from=safeupdate /out/LICENSE /usr/share/doc/pg-safeupdate/LICENSE

# pgjwt: pure SQL extension (MIT, github.com/michelp/pgjwt), vendored in this repository.
COPY images/postgres/ext/pgjwt/pgjwt.control images/postgres/ext/pgjwt/pgjwt--0.2.0.sql /usr/share/postgresql/${PG_MAJOR}/extension/
COPY images/postgres/ext/pgjwt/LICENSE /usr/share/doc/pgjwt/LICENSE

# Server configuration. "postgres -D /etc/postgresql" is the command kilerstack runs.
COPY images/postgres/postgresql.conf images/postgres/pg_hba.conf images/postgres/pg_ident.conf /etc/postgresql/

# The base layer: roles, schemas, grants (the init of the Supabase image, rebuilt).
COPY internal/bootstrap/sql/image_base.sql /usr/share/kilerstack/image_base.sql
COPY images/postgres/init/ /docker-entrypoint-initdb.d/

# Same superuser, database and locale as the Supabase image.
ENV POSTGRES_USER=supabase_admin \
    POSTGRES_DB=postgres \
    POSTGRES_INITDB_ARGS="--locale-provider=icu --icu-locale=en_US.UTF-8 --encoding=UTF-8"

CMD ["postgres", "-D", "/etc/postgresql"]
