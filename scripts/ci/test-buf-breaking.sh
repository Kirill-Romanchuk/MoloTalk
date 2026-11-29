#!/usr/bin/env bash
# Контрольные случаи для штатного сравнения контрактов с базовым коммитом.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fixture="$(mktemp -d)"
trap 'rm -rf -- "${fixture}"' EXIT
mkdir -p "${fixture}/scripts/ci" "${fixture}/api/proto"
cp "${script_dir}/buf-breaking.sh" "${fixture}/scripts/ci/"
check="${fixture}/scripts/ci/buf-breaking.sh"

cat > "${fixture}/api/buf.yaml" <<'YAML'
version: v2
modules:
  - path: proto
breaking:
  use:
    - FILE
YAML

write_contract() {
  {
    cat <<'PROTO'
syntax = "proto3";

package fixture.v1;

message Request {}
message Response {}

service CompatibilityService {
PROTO
    for method in "$@"; do
      printf '  rpc %s(Request) returns (Response);\n' "${method}"
    done
    printf '}\n'
  } > "${fixture}/api/proto/compatibility.proto"
}

write_contract Read List
git -C "${fixture}" init --quiet
git -C "${fixture}" add api
git -C "${fixture}" \
  -c user.name='Buf test' -c user.email='buf-test@example.invalid' \
  -c commit.gpgsign=false -c core.hooksPath=/dev/null \
  commit --quiet -m 'Base contract for compatibility check'
base="$(git -C "${fixture}" rev-parse HEAD)"

write_contract Read List Status
bash "${check}" "${base}"
echo "PASS buf breaking accepts a compatible RPC addition"

write_contract List
if output="$(bash "${check}" "${base}" 2>&1)"; then
  echo "buf breaking accepted removal of CompatibilityService/Read" >&2
  exit 1
fi
if ! grep -Eq 'RPC "Read".*"CompatibilityService".*deleted' <<< "${output}"; then
  printf 'Expected a diagnostic for deleted CompatibilityService/Read:\n%s\n' "${output}" >&2
  exit 1
fi
printf '%s\n' "${output}"
echo "PASS buf breaking detects an RPC removal"

missing_base='ffffffffffffffffffffffffffffffffffffffff'
if output="$(bash "${check}" "${missing_base}" 2>&1)"; then
  echo "buf breaking accepted an unavailable base" >&2
  exit 1
fi
if ! grep -Fq "базовый коммит ${missing_base} недоступен в checkout" <<< "${output}"; then
  printf 'Expected a separate diagnostic for the unavailable base:\n%s\n' "${output}" >&2
  exit 1
fi
echo "PASS buf breaking reports an unavailable base separately"
