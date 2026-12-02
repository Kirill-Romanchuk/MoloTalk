#!/bin/sh
# Однократная подготовка закрытого bucket. Скрипт идемпотентен: существующий
# bucket сохраняется вместе с объектами, анонимный доступ закрывается повторно.
set -eu

: "${MINIO_ENDPOINT:?MINIO_ENDPOINT is required}"
: "${MINIO_ROOT_USER:?MINIO_ROOT_USER is required}"
: "${MINIO_ROOT_PASSWORD:?MINIO_ROOT_PASSWORD is required}"
: "${MINIO_BUCKET:?MINIO_BUCKET is required}"
: "${MEDIA_S3_ACCESS_KEY:?MEDIA_S3_ACCESS_KEY is required}"
: "${MEDIA_S3_SECRET_KEY:?MEDIA_S3_SECRET_KEY is required}"

case "$MINIO_BUCKET" in
  *[!a-z0-9.-]*) echo "invalid bucket name" >&2; exit 1 ;;
esac

echo "preparing bucket ${MINIO_BUCKET}"

mc alias set local "${MINIO_ENDPOINT}" "${MINIO_ROOT_USER}" "${MINIO_ROOT_PASSWORD}" >/dev/null
mc mb --ignore-existing "local/${MINIO_BUCKET}"
mc anonymous set none "local/${MINIO_BUCKET}"

policy=$(mktemp)
trap 'rm -f -- "$policy"' EXIT
cat >"$policy" <<JSON
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject"],
      "Resource":["arn:aws:s3:::${MINIO_BUCKET}/avatars/*","arn:aws:s3:::${MINIO_BUCKET}/messages/*"]},
    {"Effect":"Allow","Action":["s3:ListBucket"],"Resource":"arn:aws:s3:::${MINIO_BUCKET}",
      "Condition":{"StringLike":{"s3:prefix":["avatars/versions/*","messages/versions/*"]}}}
  ]
}
JSON
mc admin policy create local molotalk-avatar "$policy" >/dev/null 2>&1 ||
  { echo "cannot provision avatar policy" >&2; exit 1; }
mc admin user add local "$MEDIA_S3_ACCESS_KEY" "$MEDIA_S3_SECRET_KEY" >/dev/null 2>&1 ||
  { echo "cannot provision avatar service identity" >&2; exit 1; }
mc admin policy attach local molotalk-avatar --user "$MEDIA_S3_ACCESS_KEY" >/dev/null 2>&1 ||
  mc admin user info --json local "$MEDIA_S3_ACCESS_KEY" | grep -q '"policyName":"molotalk-avatar"' ||
  { echo "cannot attach avatar policy" >&2; exit 1; }

echo "bucket ${MINIO_BUCKET} is ready"
