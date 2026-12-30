#!/usr/bin/env bash
# Disposable, socket-only cluster. Never use the caller's PostgreSQL settings.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
for name in $(compgen -v PG); do unset "$name"; done
unset READIUM_LCP_DATABASE_FILE READIUM_LSD_DATABASE_FILE READIUM_DEVELOPMENT READIUM_WRITER
root=$(mktemp -d /tmp/readium-test.XXXXXXXX)
cleanup() {
  if [[ -f "$root/db/postmaster.pid" ]]; then
    pg_ctl -D "$root/db" -m fast -w stop || return 1
  fi
  rm -rf -- "$root"
}
trap cleanup EXIT
initdb -D "$root/db" -U owner --auth-local=trust --auth-host=reject --no-locale -E UTF8 >/dev/null
pg_ctl -D "$root/db" -l "$root/postgres.log" -o "-k $root -c listen_addresses='' -c max_connections=64" -w start
export PGHOST="$root" PGUSER=owner PGPORT=5432
for service in lcp lsd; do
  createdb "readium_$service"
  psql -X -w -v ON_ERROR_STOP=1 -q -1 -d "readium_$service" -f dbmodel/postgres/"$service"/V*.sql
  psql -X -w -v ON_ERROR_STOP=1 -q -d "readium_$service" <<SQL
CREATE ROLE ${service}_app LOGIN;
REVOKE ALL ON DATABASE readium_$service FROM PUBLIC;
GRANT CONNECT ON DATABASE readium_$service TO ${service}_app;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO ${service}_app;
GRANT SELECT ON readium_schema TO ${service}_app;
SQL
done
psql -X -w -v ON_ERROR_STOP=1 -q -d readium_lcp <<'SQL'
GRANT SELECT, INSERT ON content, applied_patch TO lcp_app;
GRANT SELECT, INSERT, UPDATE ON license, status_notification TO lcp_app;
GRANT DELETE ON status_notification TO lcp_app;
SQL
psql -X -w -v ON_ERROR_STOP=1 -q -d readium_lsd <<'SQL'
GRANT SELECT, INSERT ON event TO lsd_app;
GRANT SELECT, INSERT, UPDATE ON license_status, rights_change TO lsd_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO lsd_app;
SQL
READIUM_TEST_SOCKET="$root" go test -mod=readonly -count=1 "$@" ./internal/postgrestest
