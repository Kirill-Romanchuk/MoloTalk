#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
report=reports/history-recovery/run.txt
mkdir -p "$(dirname "$report")"
export MOLOTALK_RECOVERY=1
go -C backend test -count=1 -timeout=12m -tags=integration -run '^TestHistoryRecoveryDrill$' -v ./internal/recovery | tee "$report"
