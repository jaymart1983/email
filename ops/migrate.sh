#!/usr/bin/env bash
# Idempotently applies db/migrations/*.sql against the Compose PostgreSQL db container
# and configures login passwords for the least-privilege email_app role.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
ENV_FILE="${1:-/mnt/user/appdata/email/env/email.env}"

if [ ! -f "$ENV_FILE" ]; then
  echo "error: env file not found: $ENV_FILE" >&2
  exit 1
fi

set -a
# shellcheck disable=SC1090
source "$ENV_FILE"
set +a

COMPOSE="docker compose -p email -f ${ROOT_DIR}/ops/compose.yml --env-file ${ENV_FILE}"

$COMPOSE exec -T db psql -U email_owner -d email -v ON_ERROR_STOP=1 <<'SQL'
CREATE TABLE IF NOT EXISTS public.schema_migrations (
    version TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
SQL

for f in "${ROOT_DIR}"/db/migrations/*.sql; do
  ver="$(basename "$f")"
  applied="$($COMPOSE exec -T db psql -U email_owner -d email -tAc "SELECT 1 FROM public.schema_migrations WHERE version = '${ver}'")"
  if [ "$applied" = "1" ]; then
    echo "skip: ${ver} (already applied)"
    continue
  fi
  echo "apply: ${ver}"
  # Extract only the -- migrate:up section
  awk '/^-- migrate:up/{flag=1;next}/^-- migrate:down/{flag=0}flag' "$f" \
    | $COMPOSE exec -T db psql -U email_owner -d email -v ON_ERROR_STOP=1
  $COMPOSE exec -T db psql -U email_owner -d email -v ON_ERROR_STOP=1 \
    -c "INSERT INTO public.schema_migrations(version) VALUES ('${ver}') ON CONFLICT DO NOTHING;"
done

# Ensure email_app role can login with EMAIL_DB_APP_PASSWORD
$COMPOSE exec -T db psql -U email_owner -d email -v ON_ERROR_STOP=1 \
  -v app_pass="${EMAIL_DB_APP_PASSWORD}" <<'SQL'
ALTER ROLE email_app WITH LOGIN PASSWORD :'app_pass';
SQL

echo "Migrations complete."
