#!/usr/bin/env bash
# Сборка образа Incus `ra-base` (Ubuntu + sshd только по ключам + user с linger + syncthing + python3 + node + Happier CLI, claude, codex, agy).
# Идемпотентно: образ с тем же отпечатком версий (свойство user.ra-base-hash) не пересобирается. Запускать через `heavy bash ra-base-build.sh`.
# RA_HAPPIER_VERSION / RA_CLAUDE_CHANNEL / RA_CODEX_VERSION — версии (пусто = актуальная/stable); секретов в образе нет.
# Без секретов и без host key (генерируется на первом старте контейнера). Запуск: bash ra-base-build.sh
# RA_SRC_IMAGE — исходный образ (по умолчанию первый локальный ubuntu-образ, иначе images:ubuntu/24.04).
set -euo pipefail
I="sudo -n incus"
HERE="$(cd "$(dirname "$0")" && pwd)"
B=ra-base-build
HV="${RA_HAPPIER_VERSION:-}"; CC="${RA_CLAUDE_CHANNEL:-stable}"; CX="${RA_CODEX_VERSION:-latest}"
WANT="$(printf 'happier=%s claude=%s codex=%s script=%s profile=%s' "$HV" "$CC" "$CX" "$(sha256sum "$0" | cut -c1-16)" "$(sha256sum "$HERE/ra-user.profile.yaml" | cut -c1-16)" | sha256sum | cut -c1-24)"
HAVE="$($I image list ra-base -f json 2>/dev/null | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d[0]["properties"].get("user.ra-base-hash","") if d else "")' 2>/dev/null || true)"
[ "$HAVE" != "$WANT" ] || { echo "ra-base уже собран (версии те же), пересборка не нужна"; exit 0; }
SRC="${RA_SRC_IMAGE:-$($I image list -f csv -c f,d | awk -F, '/Ubuntu/{print $1; exit}')}"
SRC="${SRC:-images:ubuntu/24.04}"
$I profile show ra-user >/dev/null 2>&1 || $I profile create ra-user
$I profile edit ra-user < "$HERE/ra-user.profile.yaml"
$I delete -f "$B" >/dev/null 2>&1 || true
$I launch "$SRC" "$B" -p ra-user
trap '$I delete -f "$B" >/dev/null 2>&1 || true' EXIT
$I exec "$B" -- cloud-init status --wait >/dev/null 2>&1 || true
for _ in $(seq 1 60); do $I exec "$B" -- getent hosts archive.ubuntu.com >/dev/null 2>&1 && break; sleep 1; done
$I exec "$B" --env HV="$HV" --env CC="$CC" --env CX="$CX" -- bash -euxc '
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends openssh-server openvpn python3 curl ca-certificates syncthing sudo git nodejs npm libatomic1 tmux
id user >/dev/null 2>&1 || useradd -m -s /bin/bash user
passwd -l user; passwd -l root
mkdir -p /home/user/.ssh && chmod 700 /home/user/.ssh && touch /home/user/.ssh/authorized_keys && chmod 600 /home/user/.ssh/authorized_keys
chown -R user:user /home/user/.ssh
echo "user ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/90-user; chmod 440 /etc/sudoers.d/90-user
loginctl enable-linger user
# агенты и Happier CLI — официальные установщики, под user; без секретов и без входа в аккаунты
runuser -u user -- env HOME=/home/user bash -euc "curl -fsSL --proto =https https://happier.dev/install | bash -s -- --yes ${HV:+--version $HV}"
runuser -u user -- env HOME=/home/user bash -euc "curl -fsSL --proto =https https://claude.ai/install.sh | bash -s -- $CC"
runuser -u user -- env HOME=/home/user bash -euc "curl -fsSL --proto =https https://antigravity.google/cli/install.sh | bash"
npm install -g "@openai/codex@$CX"
# провайдер-CLI, которые Happier человека запускает для выданных аккаунтов (выдача доустанавливает, только если их нет)
runuser -u user -- env HOME=/home/user bash -euc "/home/user/.local/bin/happier install provider codex; /home/user/.local/bin/happier install provider agy"
# Syncthing 2.1.7 для Диска — тот же архив и SHA256, что в disk/server-disk.sh (bootstrap не качает, если бинарник на месте)
runuser -u user -- env HOME=/home/user bash -euc "d=/home/user/.local/share/remote-disk; mkdir -p \$d/bin; t=\$(mktemp); curl -fsSL --proto =https https://github.com/syncthing/syncthing/releases/download/v2.1.7/syncthing-linux-amd64-v2.1.7.tar.gz -o \$t; echo \"2edc416e7ed136b7c858ed5f3f02a3b8316589605e54c380228ceea7acbf0142  \$t\" | sha256sum -c -; tar -xzf \$t -C \$d/bin --strip-components=1 syncthing-linux-amd64-v2.1.7/syncthing; rm -f \$t; chmod 755 \$d/bin/syncthing; \$d/bin/syncthing --version | head -c 40"
# syncthing как пользовательская служба (systemd --user)
install -d -o user -g user /home/user/.config/systemd/user/default.target.wants
ln -sf /usr/lib/systemd/user/syncthing.service /home/user/.config/systemd/user/default.target.wants/syncthing.service
chown -h user:user /home/user/.config/systemd/user/default.target.wants/syncthing.service
cat > /etc/ssh/sshd_config.d/10-ra.conf <<CFG
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
PubkeyAuthentication yes
AllowUsers user
CFG
cat > /etc/ssh/sshd_config.d/20-ra-limits.conf <<CFG
ClientAliveInterval 15
ClientAliveCountMax 3
MaxStartups 30:50:100
LoginGraceTime 20
CFG
# host key — свой у каждого контейнера, на первом старте
rm -f /etc/ssh/ssh_host_*
cat > /etc/systemd/system/ra-hostkeys.service <<CFG
[Unit]
Description=Generate ssh host keys once
Before=ssh.service ssh.socket
ConditionPathExists=!/etc/ssh/ssh_host_ed25519_key
[Service]
Type=oneshot
ExecStart=/usr/bin/ssh-keygen -A
[Install]
WantedBy=multi-user.target
CFG
systemctl enable ra-hostkeys.service ssh.service
systemctl disable ssh.socket 2>/dev/null || true
apt-get clean; rm -rf /var/lib/apt/lists/* /etc/machine-id; touch /etc/machine-id
'
$I stop "$B"
$I image delete ra-base >/dev/null 2>&1 || true
$I publish "$B" --alias ra-base "user.ra-base-hash=$WANT"
echo "ra-base готов"
