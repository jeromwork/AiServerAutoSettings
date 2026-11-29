#!/usr/bin/env bash
# Дымовой прогон ядра на Linux ДО установки на ПК (<2 мин): старт ядра с тестовым home и конфигом из
# server/agent-tools/ra-config-v2.py (имя ПК SmokeLinux; ключ идёт во ВРЕМЕННЫЙ authorized_keys, настоящий не трогаем;
# все адреса путей подменяются на 127.0.0.1:1, наружу ничего не уходит), затем второй старт поверх первого (handover).
# Проверяет: sing-box канала стартовал, нет «no bindable port» / net-fatal / net-port, ошибок singbox в журнале нет.
# VPN/TUN в прогоне выключены (--no-tun): без root честный отказ проверяет отдельный тест. Запуск: bash go/tools/smoke.sh
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
source tools/versions.env
export GOROOT="${GOROOT:-$HOME/.local/opt/$GO_VERSION}" PATH="${GOROOT:-$HOME/.local/opt/$GO_VERSION}/bin:$PATH"
ROOT=$(cd .. && pwd)
T=${SMOKE_DIR:-$PWD/tmp/smoke}
fail() { echo "SMOKE FAIL: $*" >&2; exit 1; }
cleanup() {
  pkill -TERM -f "$T/ra3 run" 2>/dev/null || true
  rm -f "$T/cfg.json" "$T/pw"; rm -rf "$T/h"
}
trap cleanup EXIT
rm -rf "$T"; mkdir -p "$T/h/.ssh" "$T/h/.config" "$T/home"
[[ -d "$HOME/.config/remoteagents" ]] || fail "нет ~/.config/remoteagents (config-export.json) для ra-config-v2.py"
ln -s "$HOME/.config/remoteagents" "$T/h/.config/remoteagents"
: > "$T/h/.ssh/authorized_keys"; : > "$T/pw"; chmod 700 "$T"

timeout 60 go build -o "$T/ra3" ./cmd/remoteagents || fail "сборка"
HOME="$T/h" RA_PASSWORD= timeout 60 python3 -I "$ROOT/server/agent-tools/ra-config-v2.py" SmokeLinux "$T/cfg.json" --no-fetch >/dev/null \
  || fail "генерация конфига ra-config-v2.py"
python3 -I - "$T/cfg.json" <<'PY'
import json, sys
p = sys.argv[1]; c = json.load(open(p))
c['server'].update(host='127.0.0.1', port=1)
for r in c['paths'].get('relays', []): r.update(host='127.0.0.1', port=1)
for w in c['paths'].get('wsEntries', []): w.update(host='127.0.0.1', address='127.0.0.1', port=1)
c['lan'] = []; c.get('happier', {}).get('localWeb', {}).update(enabled=False)
json.dump(c, open(p, 'w'))
PY
chmod 600 "$T/cfg.json"

run_core() { # n секунд
  timeout "$2" "$T/ra3" run --home "$T/home" --config "$T/cfg.json" --password-file "$T/pw" --no-tun --pc SmokeLinux \
    >"$T/core$1.out" 2>&1 &
  PID=$!
}
waitlog() { # шаблон, сек: ждём событие в журнале (опрос только в тесте, не в продукте)
  for ((i = 0; i < $2 * 10; i++)); do
    grep -qs -- "$1" "$T"/home/logs/*.jsonl "$T"/home/logs/errors.log && return 0
    sleep 0.1
  done
  return 1
}
starts() { cat "$T"/home/logs/lab-core-*.jsonl 2>/dev/null | grep -c '"ev":"core: start"' || true; }

run_core 1 60; p1=$PID
waitlog '"ev":"race-start"' 40 || fail "первое ядро: канал не начал гонку путей (sing-box/порты), см. $T/home/logs"
# handover: сторож просит старое ядро выйти и сразу поднимает новое
kill -TERM "$p1" 2>/dev/null || true
wait "$p1" 2>/dev/null || true   # блокировка ядра: новое поднимается сразу после выхода старого
run_core 2 60; p2=$PID
for ((i = 0; i < 100; i++)); do [[ $(starts) -ge 2 ]] && break; sleep 0.1; done
[[ $(starts) -ge 2 ]] || fail "второе ядро не стартовало (core: start x$(starts)): $(head -c 300 "$T/core2.out")"
sleep 6   # второе ядро проходит рендер путей и запуск sing-box
kill -TERM "$p2" 2>/dev/null || true; wait "$p1" "$p2" 2>/dev/null || true

if grep -qsE "no bindable port|core: net-fatal|core: net-port|singbox: port|singbox\.port-failed" "$T"/home/logs/*.jsonl "$T"/home/logs/errors.log; then
  grep -hE "no bindable port|net-fatal|net-port|singbox: port" "$T"/home/logs/errors.log | cut -c1-300 | head -5 >&2
  fail "ошибка выбора порта/запуска sing-box"
fi
n=$(cat "$T"/home/logs/*.jsonl | grep -c '"ev":"race-start"' || true)
[[ $n -ge 2 ]] || fail "гонка путей стартовала $n раз, ожидалось 2 (по разу на каждое ядро)"
echo "SMOKE OK: ядро x$(starts), handover без ошибок порта, race-start x$n"
