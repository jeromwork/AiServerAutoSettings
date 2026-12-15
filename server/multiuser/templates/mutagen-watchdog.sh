#!/usr/bin/env bash
# Сторож сессий Mutagen: запускается user-таймером раз в минуту (ra-selfheal-apply). К ПК не подключается сам:
# ПК выключен -> mutagen сам ждёт и переподключается; сторож лишь изредка делает resume и (редко) перезапускает демон.
# Halted* (корень пуст/удалён/сменил тип) и конфликты — защитные состояния: сам не решает, пишет в журнал.
set -u
ST="${XDG_STATE_HOME:-$HOME/.local/state}/mutagen-watchdog"; mkdir -p "$ST"
LOG="$ST/watchdog.log"
BAD_AFTER=${BAD_AFTER:-300}          # с какой минуты «плохо» начинаем resume
RESUME_EVERY=${RESUME_EVERY:-600}    # не чаще раза в N с
RESTART_AFTER=${RESTART_AFTER:-900}  # с какой минуты «плохо» перезапускаем демон
RESTART_EVERY=${RESTART_EVERY:-1800} # не чаще раза в N с
now=$(date +%s)
log() { echo "$(date '+%F %T') $*" >> "$LOG"; [ "$(wc -l < "$LOG")" -gt 1000 ] && { tail -500 "$LOG" > "$LOG.t" && mv "$LOG.t" "$LOG"; }; return 0; }
age() { [ -f "$ST/$1" ] && echo $(( now - $(cat "$ST/$1") )) || echo 0; }
due() { [ ! -f "$ST/$1" ] || [ $(( now - $(cat "$ST/$1") )) -ge "$2" ]; }
stamp() { echo "$now" > "$ST/$1"; }

T='{{range .}}{{.Identifier}}|{{.Name}}|{{.Status}}|{{.LastError}}|{{len .Conflicts}}|{{.Paused}}{{println}}{{end}}'
out=$(timeout 20 mutagen sync list --template "$T" 2>&1); rc=$?
worst=0; ids=""
if [ $rc -ne 0 ]; then
  [ -f "$ST/bad.daemon" ] || { stamp bad.daemon; log "демон не отвечает: $(echo "$out" | head -1)"; }
  [ "$(age bad.daemon)" -ge "$BAD_AFTER" ] && worst=$(age bad.daemon)
else
  rm -f "$ST/bad.daemon"
  while IFS='|' read -r id name status err conf paused; do
    [ -n "$id" ] || continue
    ids="$ids $id"
    case "$status" in
      Halted*)  [ -f "$ST/halt.$id" ] || { stamp "halt.$id"; log "$name: $status — защитная остановка, сам не возобновляю"; }; rm -f "$ST/bad.$id"; continue ;;
      Disconnected*|Connecting*|"") [ "$paused" = true ] && { rm -f "$ST/bad.$id"; continue; }
        [ -f "$ST/bad.$id" ] || { stamp "bad.$id"; log "$name: $status ${err:+($err)}"; }
        a=$(age "bad.$id"); [ "$a" -gt "$worst" ] && worst=$a
        if [ "$a" -ge "$BAD_AFTER" ] && due lastresume "$RESUME_EVERY"; then
          stamp lastresume; log "$name: плохо ${a}с — sync resume"; timeout 20 mutagen sync resume "$id" >/dev/null 2>&1
        fi ;;
      *) [ -f "$ST/bad.$id" ] && log "$name: $status — восстановилась"; rm -f "$ST/bad.$id" "$ST/halt.$id" ;;
    esac
    if [ "${conf:-0}" -gt 0 ]; then
      [ "$(cat "$ST/conf.$id" 2>/dev/null)" = "$conf" ] || { echo "$conf" > "$ST/conf.$id"; log "$name: конфликтов $conf — сам не решаю"; }
    else rm -f "$ST/conf.$id"; fi
  done <<< "$out"
fi
if [ "$worst" -ge "$RESTART_AFTER" ] && due lastrestart "$RESTART_EVERY"; then
  stamp lastrestart; log "плохо ${worst}с — перезапуск демона mutagen"
  systemctl --user restart mutagen.service >> "$LOG" 2>&1
fi
exit 0
