"""Диск человека внутри его контейнера: те же server-disk.sh и Syncthing 2.1.7, что и у пользователей хоста (serverComponents.disk).

ПК находит серверный Диск командой `bash ~/.local/share/remote-disk/server-disk.sh add-device …`, читает ports.json и
`bin/syncthing device-id`, а порт синхронизации достаёт через ssh-канал (direct-tcpip до 127.0.0.1:<listen> контейнера) —
поэтому всё лежит у пользователя `user` в ~/.local/share/remote-disk, а папки Диска — в ~/Disk.
Идемпотентно: всё на месте и службы активны — ничего не делается. Без таймеров: Syncthing — служба systemd (user), обнаружение
папок — таймер самого server-disk.sh (ставит `bootstrap`)."""
from pathlib import Path

HOME = '/home/user'
BASE = HOME + '/.local/share/remote-disk'
SERVICE_NAME = 'remoteagents-syncthing.service'
SERVICE = ('[Unit]\nDescription=RemoteDisk Syncthing\n[Service]\nExecStart=%h/.local/share/remote-disk/bin/syncthing serve '
           '--home=%h/.local/share/remote-disk --no-browser --no-restart --no-upgrade\nRestart=always\nRestartSec=2\nUMask=0077\n'
           '[Install]\nWantedBy=default.target\n')
UNIT_DIR = HOME + '/.config/systemd/user'
ASSETS = ('server-disk.sh', 'stignore.txt')
USER_ENV = 'XDG_RUNTIME_DIR=/run/user/$(id -u user) DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$(id -u user)/bus'


def sources(here):
    """server-disk.sh и stignore.txt: из пакета кода сервера (assets/disk) либо из репозитория (disk/)."""
    out = {}
    for n in ASSETS:
        for p in (here / 'assets' / 'disk' / n, here.parent / 'disk' / n):
            if p.is_file():
                out[n] = p.read_text()
                break
        else:
            raise FileNotFoundError(n)
    return out


def as_user(eng, script, **kw):
    """Команда от имени user с его user-systemd (linger у user включён в образе)."""
    return eng.sh('runuser -u user -- env HOME=%s %s sh -c %s' % (HOME, USER_ENV, _q(script)), **kw)


def _q(s):
    return "'" + s.replace("'", "'\\''") + "'"


def put(eng, dest, text, mode='644'):
    cur = eng.sh('cat ' + dest)
    if cur.returncode == 0 and cur.stdout == text:
        return False
    eng.sh('install -d -o user -g user -m 700 %s && cat > %s && chown user:user %s && chmod %s %s' % (dest.rsplit('/', 1)[0], dest, dest, mode, dest),
           input=text, check=True, change=True)
    return True


def part(eng, apply):
    box = eng.box()
    if box is None:
        return eng.row('disk', 'change', 'после создания контейнера: будет поставлен серверный Диск')
    files = sources(Path(__file__).resolve().parent)
    same = all((lambda r: r.returncode == 0 and r.stdout == t)(eng.sh('cat %s/%s' % (BASE, n))) for n, t in files.items())
    unit = eng.sh('cat %s/%s' % (UNIT_DIR, SERVICE_NAME))
    same = same and unit.returncode == 0 and unit.stdout == SERVICE
    ok = same and eng.sh('test -x %s/bin/syncthing && test -s %s/ports.json && test -d %s/Disk' % (BASE, BASE, HOME)).returncode == 0
    ok = ok and as_user(eng, 'systemctl --user is-active --quiet %s && systemctl --user is-active --quiet remote-disk-folders.timer' % SERVICE_NAME).returncode == 0
    if ok:
        return eng.row('disk', 'ready', 'серверный Диск контейнера на месте (~/Disk, Syncthing активен)')
    if not apply:
        return eng.row('disk', 'change', 'будет поставлен серверный Диск в контейнере (server-disk.sh, Syncthing, ~/Disk)')
    eng.sh('install -d -o user -g user -m 700 %s/.local %s/.local/share %s && install -d -o user -g user -m 755 %s/Disk' % (BASE, HOME, BASE, HOME), check=True, change=True)
    eng.sh('chown user:user %s/.local %s/.local/share' % (HOME, HOME))
    for n, t in files.items():
        put(eng, '%s/%s' % (BASE, n), t, '700' if n.endswith('.sh') else '600')
    # Первый bootstrap: скачивает Syncthing 2.1.7 (SHA-256 проверяется), создаёт идентичность/порты, ставит таймер обнаружения папок.
    if eng.sh('test -x %s/bin/syncthing && test -s %s/ports.json' % (BASE, BASE)).returncode != 0:
        as_user(eng, 'bash %s/server-disk.sh bootstrap' % BASE, check=True, change=True, timeout=300)
    # Дальше движок ведёт systemd (а не отцепленный процесс bootstrap). Таймер на время переключения стоит, чтобы не запустил второй.
    as_user(eng, 'systemctl --user stop remote-disk-folders.timer', change=True)
    put(eng, '%s/%s' % (UNIT_DIR, SERVICE_NAME), SERVICE)
    as_user(eng, 'systemctl --user daemon-reload', check=True)
    if as_user(eng, 'systemctl --user is-active --quiet ' + SERVICE_NAME).returncode != 0:
        as_user(eng, '%s/bin/syncthing cli --home %s operations shutdown >/dev/null 2>&1; true' % (BASE, BASE), change=True)
        # Событие, а не опрос: ждём, пока порт GUI освободится, одной командой с потолком (systemd сам перезапустит при занятости).
        as_user(eng, 'for i in $(seq 1 20); do pgrep -u user -f "syncthing serve --home" >/dev/null || break; sleep 0.25; done; true', timeout=30)
    as_user(eng, 'systemctl --user enable --now %s' % SERVICE_NAME, check=True, change=True, timeout=60)
    # Образный syncthing (apt) пользователю не нужен: у Диска свой.
    as_user(eng, 'systemctl --user disable --now syncthing.service 2>/dev/null; true', change=True)
    as_user(eng, 'systemctl --user start remote-disk-folders.timer', change=True)
    as_user(eng, 'bash %s/server-disk.sh bootstrap' % BASE, check=True, timeout=120)
    return eng.row('disk', 'ready', 'серверный Диск контейнера установлен (~/Disk, Syncthing как служба)')
