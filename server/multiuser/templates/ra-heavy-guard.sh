#!/bin/sh
# ra-heavy-guard — обёртка для тяжёлых команд в контейнере (ставит ra-agent-rules-apply; /usr/local/bin/<команда> -> этот файл).
# Тяжёлое отказывает (код 1) с подсказкой «запускать на ПК через ssh pc»; лёгкие вызовы (npm -v, config, view...) проходят к оригиналу.
# Обход — только для человека: ALLOW_HEAVY_HERE=1 <команда>. Оригинал — /usr/local/lib/ra-agent-rules/real/<команда>.
D=/usr/local/lib/ra-agent-rules
name=$(basename "$0")

run_real() {
  r=""
  [ -f "$D/real/$name" ] && r=$(cat "$D/real/$name")
  if [ -z "$r" ] || [ ! -e "$r" ]; then
    echo "$name: не установлен в контейнере (и тяжёлое здесь не ставится — запускать на ПК: ssh pc)" >&2
    exit 127
  fi
  if [ -x "$r" ]; then exec "$r" "$@"; else exec node "$r" "$@"; fi
}

deny() {
  p=""; [ -f "$D/pcpath" ] && p=$(tr '/' '\\' < "$D/pcpath" | tr -d '\n')
  [ -n "$p" ] || p='<папка проекта на ПК>'
  {
    printf '%s\n' "ra-heavy-guard: «$name $*» — тяжёлое, в контейнере не запускается (он маленький: зависает сам и вешает сервер)."
    printf '%s\n' "Запускать на компьютере хозяина:  mutagen sync flush && ssh pc \"cd /d $p && $name $*\""
    printf '%s\n' "(если на ПК PowerShell: cd <путь>; $name ...). Правило — «Тяжёлое — только на компьютере» в ~/.claude/CLAUDE.md."
  } >&2
  exit 1
}

[ "${ALLOW_HEAVY_HERE:-}" = 1 ] && run_real "$@"

light_flag() { case "${1:-}" in -v|-V|--version|-h|--help) return 0;; esac; return 1; }

case "$name" in
  npm|pnpm|yarn)
    [ $# -eq 0 ] && run_real "$@"
    sub=""; glob=0; skip=0
    for a in "$@"; do
      if [ $skip -eq 1 ]; then skip=0; continue; fi
      case "$a" in
        -g|--global|--location=global) glob=1;;
        --prefix|--cwd|--dir|-C|-w|--workspace|--registry|--userconfig|--cache|--location) skip=1;;
        -*) ;;
        *) [ -z "$sub" ] && sub="$a";;
      esac
    done
    [ -z "$sub" ] && run_real "$@"
    # глобальные установки/обновления нужны самим агентам (claude, codex, gemini, happier) — разрешены
    if [ $glob -eq 1 ]; then
      case "$sub" in install|i|add|update|up|upgrade|uninstall|remove|rm|un|r|ls|list) run_real "$@";; esac
    fi
    case "$sub" in
      config|c|get|set|view|v|info|show|ping|whoami|prefix|root|bin|help|help-search|ls|list|la|ll|outdated|search|s|se|find|cache|completion|doctor|explain|why|owner|token|profile|team|access|org|dist-tag|deprecate|repo|bugs|docs|home|pkg|query|diff|fund|login|adduser|logout|store|licenses)
        run_real "$@";;
    esac
    deny "$@";;
  npx|pnpx)
    light_flag "${1:-}" && run_real "$@"
    deny "$@";;
  *)
    light_flag "${1:-}" && run_real "$@"
    deny "$@";;
esac
