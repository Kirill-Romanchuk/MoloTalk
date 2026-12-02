#!/usr/bin/env bash
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
project=${1:?missing isolated project}
env_file=${2:?missing isolated environment}
[[ "$project" =~ ^molotalk-e2e-[a-z0-9]{8}$ && -f "$env_file" ]]
compose=(docker compose --project-directory "$repo_root" --env-file "$env_file" -p "$project"
  -f "$repo_root/deploy/docker-compose.yml" -f "$repo_root/deploy/gateway.compose.yml")

# Stop both workers while the database still holds the unconfirmed reservation.
timeout 20s "${compose[@]}" stop chat media
timeout 10s "${compose[@]}" exec -T postgres sh -ec '
  PGPASSWORD="$POSTGRES_PASSWORD" psql --no-psqlrc -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
    -c "SELECT molotalk_e2e.allow_attachment_recovery()"
'
timeout 35s "${compose[@]}" up --no-deps --no-build --wait --wait-timeout 25 chat media
