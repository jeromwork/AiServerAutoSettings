#!/usr/bin/env bash
# Установка внутри контейнера пользователем evgeniy: bash install.sh --laptop-hostkey '<ssh-ed25519 AAAA...>' [--app-pubkey файл] [--laptop-ip IP]
set -euo pipefail
SRC="$(cd "$(dirname "$0")" && pwd)"
HOSTKEY=""; APPKEY=""; IP="192.168.87.251"
while [ $# -gt 0 ]; do
  case "$1" in
    --laptop-hostkey) HOSTKEY="$2"; shift 2;;
    --app-pubkey) APPKEY="$2"; shift 2;;
    --laptop-ip) IP="$2"; shift 2;;
    *) echo "неизвестный аргумент: $1" >&2; exit 2;;
  esac
done
[ -n "$HOSTKEY" ] || { echo "нужен --laptop-hostkey" >&2; exit 2; }
HOSTKEY="$(echo "$HOSTKEY" | awk '{print $1" "$2}')"
export XDG_RUNTIME_DIR="/run/user/$(id -u)"

# 1. sshfs
command -v sshfs >/dev/null || sudo apt-get install -y sshfs

# 2. закрепление ноутбука
mkdir -p ~/.ssh && chmod 700 ~/.ssh
echo "laptop-ealn $HOSTKEY" > ~/.ssh/known_hosts_laptop
touch ~/.ssh/config
if ! grep -q '^Host laptop$' ~/.ssh/config; then
  [ -z "$(tail -c1 ~/.ssh/config)" ] || echo >> ~/.ssh/config
  cat >> ~/.ssh/config <<CFG
# >>> codex-laptop
Host laptop
  HostName $IP
  User user
  IdentityFile ~/.ssh/id_ed25519
  IdentitiesOnly yes
  BatchMode yes
  HostKeyAlias laptop-ealn
  UserKnownHostsFile ~/.ssh/known_hosts_laptop
  StrictHostKeyChecking yes
  ConnectTimeout 10
  ServerAliveInterval 15
  ServerAliveCountMax 3
  ControlMaster auto
  ControlPath ~/.ssh/cm-laptop-%C
  ControlPersist 10m
# <<< codex-laptop
CFG
fi

# 3. файлы и служба
mkdir -p ~/.local/share/codex-laptop ~/.local/bin ~/.config/systemd/user ~/laptop
install -m 755 "$SRC/laptop_mcp.py" ~/.local/share/codex-laptop/laptop_mcp.py
install -m 755 "$SRC/codex-laptop-gate" ~/.local/bin/codex-laptop-gate
UNIT=~/.config/systemd/user/laptop-sshfs.service
sed -e "s/@UID@/$(id -u)/" -e "s/@GID@/$(id -g)/" "$SRC/laptop-sshfs.service" > "$UNIT.new"
CHANGED=1; cmp -s "$UNIT.new" "$UNIT" && CHANGED=0
mv "$UNIT.new" "$UNIT"
if ! mountpoint -q ~/laptop; then touch ~/laptop/НЕ_СМОНТИРОВАНО_sshfs_ноутбука; fi
systemctl --user daemon-reload
systemctl --user enable --now laptop-sshfs.service
[ "$CHANGED" = 0 ] || systemctl --user restart laptop-sshfs.service

# 4. CODEX_HOME приложения
mkdir -p ~/.codex-laptop
TMP="$(mktemp)"
if [ -f ~/.codex/config.toml ]; then
  awk '/^\[/{exit} /^model/{print}' ~/.codex/config.toml > "$TMP.model"
else : > "$TMP.model"; fi
sed -e "s|@HOME@|$HOME|" "$SRC/config.toml.tmpl" | awk -v mf="$TMP.model" '
  /^# model = /{ while ((getline l < mf) > 0) print l; next } {print}' > "$TMP"
if [ -f ~/.codex-laptop/config.toml ] && ! cmp -s "$TMP" ~/.codex-laptop/config.toml; then
  cp ~/.codex-laptop/config.toml ~/.codex-laptop/config.toml.bak
fi
cp "$TMP" ~/.codex-laptop/config.toml
{ cat "$SRC/AGENTS.laptop.md"; [ ! -f ~/.codex/AGENTS.md ] || cat ~/.codex/AGENTS.md; } > ~/.codex-laptop/AGENTS.md
rm -f "$TMP" "$TMP.model"
ln -sfn ~/.codex/auth.json ~/.codex-laptop/auth.json
ln -sfn ~/.codex/skills ~/.codex-laptop/skills

# 5. git
GV="$(git --version | awk '{print $3}')"
if [ "$(printf '%s\n2.46\n' "$GV" | sort -V | head -1)" = "2.46" ]; then
  git config --global --get-all safe.directory | grep -qxF '/home/evgeniy/laptop/*' || git config --global --add safe.directory '/home/evgeniy/laptop/*'
else
  for g in ~/laptop/*/.git; do
    [ -e "$g" ] || continue
    d="$(dirname "$g")"
    git config --global --get-all safe.directory | grep -qxF "$d" || git config --global --add safe.directory "$d"
  done
fi
printf '[core]\n\tfileMode = false\n' > ~/.gitconfig-laptop
git config --global includeIf."gitdir:$HOME/laptop/".path "$HOME/.gitconfig-laptop"

# 6. ключ приложения
if [ -n "$APPKEY" ]; then
  BODY="$(awk '{print $2}' "$APPKEY" | head -1)"
  TYPE="$(awk '{print $1}' "$APPKEY" | head -1)"
  touch ~/.ssh/authorized_keys
  if ! grep -qF "$BODY" ~/.ssh/authorized_keys; then
    [ -z "$(tail -c1 ~/.ssh/authorized_keys)" ] || echo >> ~/.ssh/authorized_keys
    echo "command=\"$HOME/.local/bin/codex-laptop-gate\",no-agent-forwarding,no-X11-forwarding $TYPE $BODY codex-app-laptop" >> ~/.ssh/authorized_keys
  fi
fi
echo "install.sh: готово"
