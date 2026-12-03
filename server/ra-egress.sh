#!/usr/bin/env bash
# ra-egress passwd | set-proxy ... | status — смена прокси-выхода только с отдельным паролем
set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
SCRIPT_DIR=$(cd -- "$(dirname -- "$(readlink -f -- "${BASH_SOURCE[0]}")")" && pwd)
exec python3 -I "$SCRIPT_DIR/ra_egress.py" "$@"
