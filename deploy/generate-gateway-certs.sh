#!/usr/bin/env bash
set -euo pipefail

target=${1:-deploy/data/gateway-tls}
umask 077
if test -e "$target"; then
  printf 'Certificate directory already exists: %s\n' "$target" >&2
  exit 1
fi
mkdir -p "$(dirname "$target")"
staging=$(mktemp -d "$(dirname "$target")/.gateway-certs.XXXXXX")
trap 'rm -rf "$staging"' EXIT
mkdir "$staging/files"

openssl req -x509 -new -newkey ed25519 -nodes -days 30 -subj /CN=molotalk-local-ca \
  -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign \
  -keyout "$staging/ca.key" -out "$staging/files/ca.pem"

for service in auth chat gateway media presence; do
  usage=serverAuth
  case "$service" in
    gateway) usage=clientAuth ;;
    chat|media|presence) usage=serverAuth,clientAuth ;;
  esac
  openssl req -new -newkey ed25519 -nodes -subj "/CN=$service" \
    -keyout "$staging/files/$service.key" -out "$staging/$service.csr"
  cat > "$staging/extensions" <<CONFIG
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature
extendedKeyUsage=$usage
subjectAltName=DNS:$service,URI:urn:molotalk:service:$service
CONFIG
  openssl x509 -req -days 30 -in "$staging/$service.csr" -CA "$staging/files/ca.pem" \
    -CAkey "$staging/ca.key" -CAcreateserial -CAserial "$staging/ca.srl" \
    -extfile "$staging/extensions" -out "$staging/files/$service.pem"
done

# Docker Compose mounts individual files for non-root service users.
# The host directory restricts access to the generated private keys.
chmod 644 "$staging/files/"*
mv -T "$staging/files" "$target"
