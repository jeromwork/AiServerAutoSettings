# codex-laptop: приложение Codex на ноутбуке, модель в контейнере, команды и файлы на ноутбуке

Схема: Codex (ноутбук) --ssh--> evgeniy2:2222 (ключ `codex_evgeniy2` с принудительной командой `codex-laptop-gate`,
она задаёт `CODEX_HOME=~/.codex-laptop`) -> app-server. Команды: MCP `laptop_exec` -> `ssh laptop` (Git Bash ноутбука).
Файлы: sshfs `C:/Users/user/Disk` -> `~/laptop` (служба `laptop-sshfs`). Обычный `~/.codex` не меняется;
`auth.json` и `skills` — симлинки на `~/.codex`. `shell_tool` и `unified_exec` выключены, правила — `~/.codex-laptop/AGENTS.md`.
Ноутбук закреплён: `Host laptop` + `known_hosts_laptop` (ключ ноутбука) + StrictHostKeyChecking: на адресе стационарного ПК ssh откажет.

## Установка (в контейнере, пользователь evgeniy)
    bash install.sh --laptop-hostkey 'ssh-ed25519 AAAA...' [--app-pubkey codex_evgeniy2.pub] [--laptop-ip 192.168.87.251]
Ключ хоста: `ssh pc "type C:\ProgramData\ssh\ssh_host_ed25519_key.pub"` (hostname должен быть WIN-EALN65TS35C).
Повторный запуск безопасен. На ноутбуке: ключ `C:\Users\user\.ssh\codex_evgeniy2` и Host `codex-evgeniy2` (192.168.87.25:2222) в `.ssh\config`.

## Владельцу в приложении Codex
Settings -> Connections -> удалённые SSH-подключения -> `codex-evgeniy2` -> папка `/home/evgeniy/laptop/<проект>`;
режим Full access; ноутбук в VPN клиники.

## Диагностика
- `systemctl --user status laptop-sshfs`; `ssh laptop hostname` -> WIN-EALN65TS35C
- ошибки обновления токена: удалить симлинк `~/.codex-laptop/auth.json` и `CODEX_HOME=~/.codex-laptop codex login --device-auth`
