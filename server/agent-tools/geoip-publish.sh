#!/usr/bin/env bash
# Публикует свежий geoip-ru.srs для клиентов (v3): файл в releases/geoip-<sha8>/ (его отдаёт ra-lab на 127.0.0.1:8199
# как /ra-releases/geoip-<sha8>/geoip-ru.srs) и манифест releases/geoip.json {name, sha256, path, url};
# манифест читает ra-config-v2.py и вписывает в vpn.direct.geoip.lists. Запускает ведущая сессия/владелец, не агенты.
set -euo pipefail
REL="${RA_RELEASES:-$HOME/.local/share/ra-lab/releases}"
REPO=SagerNet/sing-geoip
mkdir -p "$REL"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT

# Закрепляем URL запасного источника по коммиту ветки rule-set (иначе sha разойдётся со временем).
commit="$(curl -fsSL --max-time 30 "https://api.github.com/repos/$REPO/commits/rule-set" | python3 -c 'import json,sys;print(json.load(sys.stdin)["sha"])' 2>/dev/null || true)"
ref="${commit:-rule-set}"
url="https://raw.githubusercontent.com/$REPO/$ref/geoip-ru.srs"
curl -fsSL --max-time 120 -o "$tmp/geoip-ru.srs" "$url"

size="$(stat -c %s "$tmp/geoip-ru.srs")"
if [ "$size" -lt 1024 ] || [ "$size" -gt 16777216 ]; then echo "geoip-publish: подозрительный размер $size" >&2; exit 1; fi
head -c 3 "$tmp/geoip-ru.srs" | grep -q '^SRS' || { echo "geoip-publish: это не rule-set (.srs)" >&2; exit 1; }
sha="$(sha256sum "$tmp/geoip-ru.srs" | cut -d' ' -f1)"
tag="geoip-${sha:0:8}"

mkdir -p "$REL/$tag"
install -m 0644 "$tmp/geoip-ru.srs" "$REL/$tag/geoip-ru.srs"
python3 - "$sha" "$tag" "$url" "$REL/geoip.json" <<'PY'
import json, os, sys
sha, tag, url, out = sys.argv[1:5]
m = {"name": "ru", "sha256": sha, "path": "ra-releases/%s/geoip-ru.srs" % tag, "url": url}
tmp = out + ".tmp"
with open(tmp, "w") as f:
    json.dump(m, f, ensure_ascii=False, indent=2)
os.replace(tmp, out)
PY
# старые выпуски списка — оставляем два последних
ls -dt "$REL"/geoip-*/ 2>/dev/null | tail -n +3 | xargs -r rm -rf
echo "geoip-publish: $tag sha256=$sha"
