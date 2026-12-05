#!/usr/bin/env bash
# -----------------------------------------------------------------------------
# LOCAL DEVELOPMENT ONLY: idempotently apply the account cleanup ledger migration
# (config/migrations/20261105_account_cleanup.up.sql) to the local dev database.
#
# Why this exists
#   The account deletion ledger table public.account_storage_cleanups is checked
#   fail-closed: if it is missing, signed-in users get 403 when reading their own
#   tasks. `server migrate` refuses to run outside managed environments (canary,
#   staging, production) and the dev database is built by AutoMigrate, which never
#   creates this table. This script closes that gap for local runs only.
#
# What it does
#   1. Refuses when APP_ENV is canary, staging or production.
#   2. Skips (exit 0) when public.account_storage_cleanups already exists.
#   3. Ensures the dev equivalent of the durability marker row that the
#      migration requires (public.backend_durability_schema, version
#      20261029_backend_durability_v1). Local AutoMigrate already created the
#      durability tables, so the unversioned-schema guard in the durability
#      migration cannot be used here; this is the same hand-applied marker
#      workaround documented for fresh databases in the runbook, scoped to dev.
#   4. Applies the UNMODIFIED account cleanup migration with ON_ERROR_STOP.
#
# It never prints DATABASE_URL, credentials or env values, and never passes the
# connection string on the command line (libpq PG* variables are used instead).
# Set SKIP_ACCOUNT_CLEANUP_LEDGER=1 to skip it, e.g. to reproduce the missing-table
# behaviour. Nothing here changes `server migrate` or any migration file.
# -----------------------------------------------------------------------------
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MIGRATION="$ROOT_DIR/config/migrations/20261105_account_cleanup.up.sql"
TAG="[PDFNest dev ledger]"

if [ "${SKIP_ACCOUNT_CLEANUP_LEDGER:-}" = "1" ]; then
    echo "$TAG SKIP_ACCOUNT_CLEANUP_LEDGER=1: not applying the account cleanup migration."
    exit 0
fi

dotenv_get() {
    [ -f "$ROOT_DIR/.env" ] || return 0
    sed -nE "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*\"?([^\"#[:space:]]+)\"?.*\$/\\1/p" "$ROOT_DIR/.env" | head -n 1
}

APP_ENV_VALUE="${APP_ENV:-$(dotenv_get APP_ENV)}"
case "$(printf '%s' "$APP_ENV_VALUE" | tr '[:upper:]' '[:lower:]')" in
    canary|staging|production)
        echo "$TAG refusing to run: APP_ENV is a managed environment. Use the release runbook." >&2
        exit 1
        ;;
esac

[ -f "$MIGRATION" ] || { echo "$TAG migration file not found." >&2; exit 1; }
command -v psql >/dev/null 2>&1 || { echo "$TAG psql not found; cannot apply the account cleanup migration." >&2; exit 1; }

URL="${DATABASE_URL:-$(dotenv_get DATABASE_URL)}"
[ -n "$URL" ] || { echo "$TAG DATABASE_URL is not set; skipping." >&2; exit 0; }

# Split postgres://user:pass@host:port/db?query into libpq environment variables.
re='^postgres(ql)?://([^:@/]*)(:([^@]*))?@([^:/?]*)(:([0-9]+))?/([^?]*)(\?(.*))?$'
if [[ ! "$URL" =~ $re ]]; then
    echo "$TAG DATABASE_URL is not a postgres:// URL; skipping." >&2
    exit 0
fi
urldecode() { printf '%b' "${1//%/\\x}"; }
export PGUSER="$(urldecode "${BASH_REMATCH[2]}")"
[ -z "${BASH_REMATCH[4]}" ] || export PGPASSWORD="$(urldecode "${BASH_REMATCH[4]}")"
export PGHOST="${BASH_REMATCH[5]:-localhost}"
export PGPORT="${BASH_REMATCH[7]:-5432}"
export PGDATABASE="$(urldecode "${BASH_REMATCH[8]}")"
if [[ "${BASH_REMATCH[10]}" =~ (^|&)sslmode=([a-z-]+) ]]; then export PGSSLMODE="${BASH_REMATCH[2]}"; fi

case "$PGHOST" in
    localhost|127.0.0.1|::1) ;;
    *) echo "$TAG database host is not local; refusing (dev only)." >&2; exit 1 ;;
esac

PSQL=(psql -X -v ON_ERROR_STOP=1 -q)

present="$("${PSQL[@]}" -At -c "SELECT to_regclass('public.account_storage_cleanups') IS NOT NULL")"
if [ "$present" = "t" ]; then
    echo "$TAG public.account_storage_cleanups already present; nothing to do."
    exit 0
fi

echo "$TAG public.account_storage_cleanups missing; applying config/migrations/20261105_account_cleanup.up.sql (dev only)."
"${PSQL[@]}" -c "
CREATE TABLE IF NOT EXISTS public.backend_durability_schema (version varchar(64) PRIMARY KEY, applied_at timestamptz NOT NULL);
INSERT INTO public.backend_durability_schema(version, applied_at) VALUES ('20261029_backend_durability_v1', now()) ON CONFLICT DO NOTHING;"
"${PSQL[@]}" -f "$MIGRATION"
echo "$TAG account cleanup ledger ready."
