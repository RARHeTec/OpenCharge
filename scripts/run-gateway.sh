#!/usr/bin/env bash
# Launch helper for launchd: load .env, assemble OC_WX_MERCHANTS, exec the gateway.
#
# Why a separate script: launchd cannot source a file, and the merchant JSON has
# to be assembled at start-up so multi-line PEMs stay on disk.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
fi

if [ -n "${OC_WX_MCH_ID:-}" ]; then
  OC_WX_MERCHANTS="$(python3 "$ROOT/scripts/wx-merchants-json.py")"
  export OC_WX_MERCHANTS
fi

exec "$ROOT/.dev/bin/gateway" \
  -addr :8768 -admin :8081 -admin-key "${ADMIN_KEYS:-key-t1:T1,key-t2:T2}" \
  -bcd-order "${BCD_ORDER:-high}" -redis 127.0.0.1:16379 \
  -dsn "postgres://opencharge:opencharge@127.0.0.1:5432/opencharge?sslmode=disable"
