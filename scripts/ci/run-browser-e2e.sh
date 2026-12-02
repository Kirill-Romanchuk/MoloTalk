#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
repo_root=$PWD
umask 077
run_dir=$(mktemp -d "${TMPDIR:-/tmp}/molotalk-e2e.XXXXXXXX")
suffix=${run_dir##*.}
project="molotalk-e2e-${suffix,,}"
report_path="reports/browser-e2e/$project/run.txt"
tools=scripts/ci/browser-e2e-tools.mjs
compose=(docker compose --project-directory "$repo_root" --env-file "$run_dir/.env" -p "$project"
  -f deploy/docker-compose.yml -f deploy/gateway.compose.yml)
owns_project=false
stage=setup
stage_started=$SECONDS
child=

report() {
  printf '%s\n' "$1" | tee -a "$report_path"
}

project_is_empty() {
  local containers networks volumes
  local label="label=com.docker.compose.project=$project"
  containers=$(timeout 10s docker ps -aq --filter "$label" 2>/dev/null) || return 1
  networks=$(timeout 10s docker network ls -q --filter "$label" 2>/dev/null) || return 1
  volumes=$(timeout 10s docker volume ls -q --filter "$label" 2>/dev/null) || return 1
  [[ -z "$containers$networks$volumes" ]]
}

run_bounded() {
  local limit=$1 status=0
  shift
  timeout --kill-after=5s "$limit" "$@" >/dev/null 2>&1 &
  child=$!
  wait "$child" || status=$?
  child=
  return "$status"
}

cleanup() {
  local status=$? cleanup_started=$SECONDS
  trap - EXIT
  trap '' INT TERM
  set +e

  if [[ -n "$child" ]]; then
    kill -TERM "$child" 2>/dev/null
    wait "$child" 2>/dev/null
  fi

  if [[ "$stage" == scenario ]]; then
    node "$tools" browser "$run_dir/browser-summary.txt" | tee -a "$report_path"
  fi
  if (( status != 0 )); then
    report "stage $stage failed $((SECONDS - stage_started))s"
  elif [[ "$stage" == scenario ]]; then
    report "stage scenario ok $((SECONDS - stage_started))s"
  fi

  if "$owns_project"; then
    if (( status != 0 )); then
      timeout 10s "${compose[@]}" ps --all --format json 2>/dev/null | node "$tools" services | tee -a "$report_path"
    fi
    if timeout --kill-after=5s 45s "${compose[@]}" down --volumes >/dev/null 2>&1 && project_is_empty; then
      report "stage cleanup ok $((SECONDS - cleanup_started))s"
    else
      report "stage cleanup failed $((SECONDS - cleanup_started))s"
      if (( status == 0 )); then status=1; fi
    fi
  fi

  rm -r -- "$run_dir" 2>/dev/null
  if [[ -e "$run_dir" ]]; then
    report "stage temporary-files failed $((SECONDS - cleanup_started))s"
    if (( status == 0 )); then status=1; fi
  fi
  exit "$status"
}

trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$(dirname "$report_path")"
report "project $project"

# Compose interpolates the shell before --env-file. Use only this run's values.
while IFS='=' read -r name _; do
  if [[ "$name" =~ ^[A-Z_][A-Z_0-9]*$ ]]; then unset "$name"; fi
done < .env.example
unset GATEWAY_TLS_DIR GATEWAY_ALLOWED_ORIGINS COMPOSE_PROFILES

ports=$(node "$tools" ports 2>/dev/null)
read -r https_port minio_port media_port <<< "$ports"
[[ "$https_port" =~ ^[0-9]+$ && "$minio_port" =~ ^[0-9]+$ && "$media_port" =~ ^[0-9]+$ &&
  "$https_port" != "$minio_port" && "$https_port" != "$media_port" && "$minio_port" != "$media_port" ]]
origin="https://localhost:$https_port"
media_origin="https://localhost:$media_port"
run_bounded 25s bash -c '
  set -e
  openssl genpkey -algorithm ED25519 -out "$1/auth.pem"
  openssl pkey -in "$1/auth.pem" -pubout -out "$1/chat.pem"
  openssl rand -out "$1/chat-cursor.key" 32
  # Compose mounts files individually for service UIDs. The parent stays private.
  chmod 644 "$1/auth.pem" "$1/chat.pem" "$1/chat-cursor.key"
  bash deploy/generate-gateway-certs.sh "$1/gateway-tls"
' configure-keys "$run_dir"
{
  sed -E '/^(HTTPS_PORT|MINIO_S3_PORT|MEDIA_S3_HTTPS_PORT|MEDIA_WEB_ORIGIN|MEDIA_S3_SECRET_KEY|AUTH_JWT_SIGNING_KEY_PATH|CHAT_JWT_VERIFY_KEY_PATH|CHAT_CURSOR_KEY_PATH|POSTGRES_PASSWORD|MINIO_ROOT_PASSWORD)=/d' .env.example
  printf 'HTTPS_PORT=%s\nMINIO_S3_PORT=%s\nGATEWAY_ALLOWED_ORIGINS=%s\n' "$https_port" "$minio_port" "$origin"
  printf 'MEDIA_S3_HTTPS_PORT=%s\nMEDIA_WEB_ORIGIN=%s\n' "$media_port" "$origin"
  printf 'AUTH_JWT_SIGNING_KEY_PATH=%s/auth.pem\nCHAT_JWT_VERIFY_KEY_PATH=%s/chat.pem\nCHAT_CURSOR_KEY_PATH=%s/chat-cursor.key\nGATEWAY_TLS_DIR=%s/gateway-tls\n' \
    "$run_dir" "$run_dir" "$run_dir" "$run_dir"
  postgres_password=$(openssl rand -hex 24 2>/dev/null) || exit 1
  minio_password=$(openssl rand -hex 24 2>/dev/null) || exit 1
  media_password=$(openssl rand -hex 24 2>/dev/null) || exit 1
  printf 'POSTGRES_PASSWORD=%s\nMINIO_ROOT_PASSWORD=%s\nMEDIA_S3_SECRET_KEY=%s\n' "$postgres_password" "$minio_password" "$media_password"
  unset postgres_password minio_password media_password
} >"$run_dir/.env"

project_is_empty
owns_project=true
run_bounded 600s "${compose[@]}" up --build --wait --wait-timeout 180
run_bounded 10s node "$tools" ready "$origin"
run_bounded 10s "${compose[@]}" exec -T postgres sh -ec '
  PGPASSWORD="$POSTGRES_PASSWORD" psql --no-psqlrc -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"
' database-fixtures "$(cat scripts/ci/avatar-commit-retry.sql scripts/ci/message-attachment-restart.sql)"
report "stage setup ok $((SECONDS - stage_started))s"

stage=scenario
stage_started=$SECONDS
: > "$run_dir/browser-summary.txt"
run_bounded 360s env -u DEBUG -u PWDEBUG MOLOTALK_E2E_BASE_URL="$origin" MOLOTALK_E2E_MEDIA_ORIGIN="$media_origin" \
  MOLOTALK_E2E_PROJECT="$project" MOLOTALK_E2E_ENV_FILE="$run_dir/.env" \
  MOLOTALK_E2E_RESULT_DIR="$run_dir/playwright" MOLOTALK_E2E_SUMMARY="$run_dir/browser-summary.txt" npm --workspace web run test:e2e
run_bounded 10s "${compose[@]}" exec -T postgres sh -ec '
  PGPASSWORD="$POSTGRES_PASSWORD" psql --no-psqlrc -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
    -c "SELECT molotalk_e2e.check_avatar_commit_retry(), molotalk_e2e.check_attachment_recovery()"
'
