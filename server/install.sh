#!/usr/bin/env bash
# Новый сервер одной командой (под root, Debian/Ubuntu):
#   curl -fsSL https://raw.githubusercontent.com/jeromwork/AiServerAutoSettings/main/server/install.sh | bash -s -- /root/master-config.json [--yes] [--plan-only]
# Идемпотентно: ставит только недостающее (git, python3), обновляет код fast-forward, показывает план и применяет
# через server-apply.sh. Локальные правки в каталоге кода или расхождение веток — стоп без изменений.
set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

SRC=${RA_SRC:-/opt/remoteagents/src}
REPO=${RA_REPO:-https://github.com/jeromwork/AiServerAutoSettings.git}
BRANCH=${RA_BRANCH:-main}
YES=0
PLAN_ONLY=0
CONFIRM=()
CONFIG=

die() { echo "Стоп: $*" >&2; exit 1; }

for arg in "$@"; do
  case "$arg" in
    --yes) YES=1 ;;
    --plan-only) PLAN_ONLY=1 ;;
    --confirm-ssh-checked) CONFIRM=(--confirm-ssh-checked) ;;  # повторный запуск из НОВОГО ssh-сеанса: подтверждает сетевые изменения
    -*) die "неизвестный флаг $arg" ;;
    *) [ -z "$CONFIG" ] || die "конфиг указан дважды"; CONFIG=$arg ;;
  esac
done
[ -n "$CONFIG" ] || die "укажите путь к мастер-конфигу: ... | bash -s -- /root/master-config.json"
[ "$(id -u)" = 0 ] || die "нужен root."
[ -f "$CONFIG" ] || die "файл конфига не найден: $CONFIG"

# 1. Недостающие пакеты (только если их нет).
need=()
command -v git >/dev/null 2>&1 || need+=(git)
command -v python3 >/dev/null 2>&1 || need+=(python3)
command -v curl >/dev/null 2>&1 || need+=(curl)
if [ "${#need[@]}" -gt 0 ]; then
  command -v apt-get >/dev/null 2>&1 || die "нужны ${need[*]}, но apt-get нет (поддерживаются Debian/Ubuntu)."
  echo "Ставлю: ${need[*]}"
  DEBIAN_FRONTEND=noninteractive apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${need[@]}" ca-certificates
fi

# 2. Код: клон или fast-forward.
if [ -d "$SRC/.git" ]; then
  [ -z "$(git -C "$SRC" status --porcelain)" ] || die "в $SRC есть локальные правки; не затираю. Закоммитьте или уберите их и повторите."
  [ "$(git -C "$SRC" remote get-url origin)" = "$REPO" ] || die "origin в $SRC не совпадает с $REPO."
  git -C "$SRC" fetch --quiet origin "$BRANCH"
  git -C "$SRC" merge --ff-only --quiet FETCH_HEAD 2>/dev/null || die "$SRC разошёлся с origin/$BRANCH (не fast-forward); разберите вручную."
elif [ -e "$SRC" ] && [ -n "$(ls -A "$SRC" 2>/dev/null)" ]; then
  die "$SRC существует и не является клоном; не затираю."
else
  mkdir -p "$(dirname "$SRC")"
  git clone --quiet --branch "$BRANCH" "$REPO" "$SRC"
fi
APPLY="$SRC/server/server-apply.sh"

# 2а. Рабочий пользователь remoteagents: если в конфиге server.login = remoteagents и его нет — создаём управляемого
#     штатным скриптом (метка managed-user-v1); существующего чужого не трогаем (скрипт сам откажет).
login=$(python3 -I -c 'import json,sys; print((json.load(open(sys.argv[1],encoding="utf-8-sig")).get("server") or {}).get("login",""))' "$CONFIG")
if [ "$login" = remoteagents ] && ! id remoteagents >/dev/null 2>&1; then
  [ "$PLAN_ONLY" = 1 ] || bash "$SRC/server-agent-user-v1.sh" >/dev/null || die "не удалось создать пользователя remoteagents."
fi
[ -x "$APPLY" ] || die "не найден $APPLY."

# 2б. Команды в PATH и штатный `remoteagents` (Go v3, тот же, что на ПК): им ra-issue проверяет выдаваемый конфиг.
#     Бинарник — из релиза v3-latest, хэш сверяется с checksums.txt; ставится только если версии нет или она другая.
if [ "$PLAN_ONLY" = 0 ]; then
  ln -sfn "$SRC/server/ra-issue.sh" /usr/local/bin/ra-issue
  ln -sfn "$SRC/server/ra-user.sh" /usr/local/bin/ra-user
  ln -sfn "$SRC/server/ra-egress.sh" /usr/local/bin/ra-egress
  case "$(uname -m)" in x86_64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) arch= ;; esac
  rel=${RA_RELEASE_URL:-https://github.com/jeromwork/AiServerAutoSettings/releases/download/v3-latest}
  if [ -n "$arch" ]; then
    want=$(curl -fsSL -m 30 "$rel/version.txt" 2>/dev/null | tr -d '[:space:]' || true)
    have=$(cat /usr/local/lib/remoteagents/remoteagents.version 2>/dev/null || true)
    if [ -x /usr/local/bin/remoteagents ] && [ -n "$want" ] && [ "$want" = "$have" ]; then
      echo "remoteagents $have уже установлен."
    elif [ -n "$want" ]; then
      tmpd=$(mktemp -d); bin="remoteagents-linux-$arch"
      if curl -fsSL -m 300 -o "$tmpd/$bin" "$rel/$bin" && curl -fsSL -m 30 -o "$tmpd/checksums.txt" "$rel/checksums.txt" &&
         [ "$(sha256sum "$tmpd/$bin" | cut -d' ' -f1)" = "$(awk -v f="$bin" '$2==f||$2=="*"f{print $1}' "$tmpd/checksums.txt")" ]; then
        install -m 0755 "$tmpd/$bin" /usr/local/bin/remoteagents
        mkdir -p /usr/local/lib/remoteagents; printf '%s' "$want" > /usr/local/lib/remoteagents/remoteagents.version
        echo "Поставлен remoteagents $want."
      else
        echo "Предупреждение: remoteagents не скачан или хэш не сошёлся; ra-issue без него откажет (проверка конфига обязательна)." >&2
      fi
      rm -rf "$tmpd"
    else
      echo "Предупреждение: версия релиза недоступна; remoteagents не обновлён." >&2
    fi
  fi
fi

# 3. Секреты: если конфиг защищён мастер-паролем, отдаём его штатным способом server-apply
#    (маркер в stdin, не в argv и не в окружении). Пароль читаем с терминала.
run() {  # run plan|apply
  local protected
  local extra=()
  [ "$1" != apply ] || extra=(${CONFIRM[@]+"${CONFIRM[@]}"})
  protected=$(python3 -I -c 'import json,sys; c=json.load(open(sys.argv[1],encoding="utf-8-sig")); print(1 if (c.get("secrets") or {}).get("protected") else 0)' "$CONFIG")
  if [ "$protected" = 1 ]; then
    [ -r /dev/tty ] || die "конфиг защищён паролем, а терминала для ввода нет."
    local pw
    read -rsp "Мастер-пароль конфига (не отображается): " pw </dev/tty; echo >&2
    { cat "$CONFIG"; printf '\n---remoteagents-stdin---\n'
      printf '%s' "$pw" | python3 -I -c 'import json,sys; print(json.dumps({"masterPassword": sys.stdin.read()}))'; } |
      "$APPLY" "$1" --config - --secrets-stdin ${extra[@]+"${extra[@]}"}
  else
    "$APPLY" "$1" --config "$CONFIG" ${extra[@]+"${extra[@]}"}
  fi
}

echo "== План (ничего не меняется) =="
run plan
[ "$PLAN_ONLY" = 0 ] || exit 0
if [ "$YES" = 0 ]; then
  [ -r /dev/tty ] || die "нужно подтверждение, а терминала нет: добавьте --yes."
  read -rp "Применить этот план? [y/N] " answer </dev/tty
  case "$answer" in y|Y|yes|да) ;; *) die "отменено, ничего не изменено." ;; esac
fi
echo "== Применяю =="
# Автоподтверждение сетевых шагов: apply идёт в живой ssh-сессии. После сетевого шага проверяем, что sshd слушает порт 22,
# а текущая сессия жива (не было SIGHUP, вывод в терминал проходит) — тогда подтверждаем; иначе сработает автооткат.
HUP=0; trap 'HUP=1' HUP
LOG=$(mktemp); trap 'rm -f "$LOG"' EXIT
set +e
rc=0
for attempt in 1 2 3 4 5 6; do
  run apply 2>&1 | tee "$LOG"; rc=${PIPESTATUS[0]}
  grep -q 'ждёт нового SSH' "$LOG" || break
  if [ "$HUP" = 0 ] && { systemctl is-active --quiet ssh || systemctl is-active --quiet sshd; } &&
     ss -ltn 2>/dev/null | grep -qE ':22[[:space:]]' && printf 'Сеанс жив, sshd слушает: подтверждаю сетевой шаг (%s).\n' "$attempt" >&2; then
    CONFIRM=(--confirm-ssh-checked)
  else
    echo "Сеанс ssh потерян или sshd не слушает: подтверждения нет, сработает автооткат." >&2
    exit 1
  fi
done
exit "$rc"
