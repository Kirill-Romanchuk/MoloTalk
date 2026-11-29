#!/usr/bin/env bash
# Выпускает временные CA и сертификаты для проверки внутреннего mTLS.
# Каталог certs/ исключён из git. Скрипт не используется в production.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/certs"
rm -rf "$root"
mkdir -p "$root"

issue_ca() {
  local name="$1" cn="$2"
  openssl req -x509 -newkey ed25519 -nodes \
    -keyout "$root/$name.key" -out "$root/$name.pem" \
    -subj "//CN=$cn" -days 2 \
    -addext "basicConstraints=critical,CA:TRUE" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" >/dev/null 2>&1
}

issue_leaf() {
  local ca="$1" name="$2" cn="$3" san="$4" eku="$5"
  openssl req -new -newkey ed25519 -nodes \
    -keyout "$root/$name.key" -out "$root/$name.csr" \
    -subj "//CN=$cn" -addext "subjectAltName=$san" >/dev/null 2>&1
  local serial=(-CAcreateserial)
  if [ -f "$root/$ca.srl" ]; then
    serial=(-CAserial "$root/$ca.srl")
  fi
  printf 'subjectAltName=%s\nextendedKeyUsage=%s\nkeyUsage=digitalSignature\n' "$san" "$eku" > "$root/$name.ext"
  openssl x509 -req -in "$root/$name.csr" \
    -CA "$root/$ca.pem" -CAkey "$root/$ca.key" "${serial[@]}" \
    -out "$root/$name.pem" -days 2 -sha256 \
    -extfile "$root/$name.ext" >/dev/null 2>&1
  rm -f "$root/$name.csr" "$root/$name.ext"
}

issue_ca ca-old "MoloTalk internal old CA"
issue_ca ca-new "MoloTalk internal new CA"

issue_leaf ca-old server-old server 'DNS:server,URI:urn:molotalk:service:auth' serverAuth
issue_leaf ca-old client-old gateway 'URI:urn:molotalk:service:gateway' clientAuth
issue_leaf ca-old client-media media 'URI:urn:molotalk:service:media' clientAuth

issue_leaf ca-new server-new server 'DNS:server,URI:urn:molotalk:service:auth' serverAuth
issue_leaf ca-new client-new gateway 'URI:urn:molotalk:service:gateway' clientAuth

cat "$root/ca-old.pem" "$root/ca-new.pem" > "$root/ca-bundle.pem"

echo "certificates written to $root"
