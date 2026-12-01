#!/usr/bin/env bash
# Сборка образа Incus `ra-base` (Ubuntu + sshd только по ключам + user с linger + syncthing + python3).
# Без секретов и без host key (генерируется на первом старте контейнера). Запуск: bash ra-base-build.sh
# RA_SRC_IMAGE — исходный образ (по умолчанию первый локальный ubuntu-образ, иначе images:ubuntu/24.04).
set -euo pipefail
I="sudo -n incus"
HERE="$(cd "$(dirname "$0")" && pwd)"
B=ra-base-build
SRC="${RA_SRC_IMAGE:-$($I image list -f csv -c f,d | awk -F, '/Ubuntu/{print $1; exit}')}"
SRC="${SRC:-images:ubuntu/24.04}"
$I profile show ra-user >/dev/null 2>&1 || $I profile create ra-user
$I profile edit ra-user < "$HERE/ra-user.profile.yaml"
$I delete -f "$B" >/dev/null 2>&1 || true
$I launch "$SRC" "$B" -p ra-user
trap '$I delete -f "$B" >/dev/null 2>&1 || true' EXIT
$I exec "$B" -- cloud-init status --wait >/dev/null 2>&1 || true
for _ in $(seq 1 60); do $I exec "$B" -- getent hosts archive.ubuntu.com >/dev/null 2>&1 && break; sleep 1; done
$I exec "$B" -- bash -euxc '
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends openssh-server python3 curl ca-certificates syncthing sudo git
id user >/dev/null 2>&1 || useradd -m -s /bin/bash user
passwd -l user; passwd -l root
mkdir -p /home/user/.ssh && chmod 700 /home/user/.ssh && touch /home/user/.ssh/authorized_keys && chmod 600 /home/user/.ssh/authorized_keys
chown -R user:user /home/user/.ssh
echo "user ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/90-user; chmod 440 /etc/sudoers.d/90-user
loginctl enable-linger user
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
$I publish "$B" --alias ra-base
echo "ra-base готов"
