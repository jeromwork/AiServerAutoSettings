#!/usr/bin/env bash
# ra-issue add|plan <user-имя.json> --master <мастер-конфиг> | list | remove <имя> --confirm <имя>
set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
SCRIPT_DIR=$(cd -- "$(dirname -- "$(readlink -f -- "${BASH_SOURCE[0]}")")" && pwd)
exec python3 -I "$SCRIPT_DIR/ra_issue.py" "$@"
