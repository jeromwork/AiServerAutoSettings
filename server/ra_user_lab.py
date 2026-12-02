"""Серверная часть Лаборатории (ra-lab) внутри контейнера человека.

ПК (программа v3) поднимает канал командой `~/.local/bin/ra-lab session --pc <ПК> --nonce <n> --port <rport> --version go-<v>`
(go/internal/channel/channel.go: проба 64 КиБ, CLAIM, токен агента ПК), а также `ra-lab evict` и `ra-lab --pc <ПК> collect --once`.
В контейнере эта команда запускается от user по ssh-входу, состояние лежит в ~/.local/state/ra-lab контейнера (общих путей хоста нет),
агент контейнера видит и ведёт СВОЙ ПК тем же `ra-lab status/exec/read/write`.
Ставится ra_lab.py (без mcp_shim.py: шим windows_* нужен только хосту с codex-remote). Идемпотентно: содержимое то же — ничего не делается."""
from pathlib import Path

HOME = '/home/user'
DIR = HOME + '/.local/share/ra-lab'
BIN = HOME + '/.local/bin/ra-lab'
WRAPPER = '#!/bin/sh\nexec python3 "$HOME/.local/share/ra-lab/ra_lab.py" "$@"\n'


def source(here):
    """ra_lab.py: из пакета кода сервера (рядом) либо из репозитория (lab/server)."""
    for p in (here / 'ra_lab.py', here.parent / 'lab' / 'server' / 'ra_lab.py'):
        if p.is_file():
            return p.read_text()
    raise FileNotFoundError('ra_lab.py')


def put(eng, dest, text, mode):
    cur = eng.sh('cat ' + dest)
    if cur.returncode == 0 and cur.stdout == text:
        return False
    eng.sh('install -d -o user -g user -m 755 %s/.local %s/.local/share %s/.local/bin %s && cat > %s && chown user:user %s && chmod %s %s'
           % (HOME, HOME, HOME, dest.rsplit('/', 1)[0], dest, dest, mode, dest), input=text, check=True, change=True)
    return True


def part(eng, apply):
    box = eng.box()
    if box is None:
        return eng.row('lab', 'change', 'после создания контейнера: будет поставлен ra-lab (канал ПК)')
    files = {DIR + '/ra_lab.py': (source(Path(__file__).resolve().parent), '644'), BIN: (WRAPPER, '755')}
    same = all((lambda r: r.returncode == 0 and r.stdout == t)(eng.sh('cat ' + d)) for d, (t, _) in files.items())
    if same:
        return eng.row('lab', 'ready', 'ra-lab контейнера на месте (~/.local/bin/ra-lab)')
    if not apply:
        return eng.row('lab', 'change', 'будет поставлен ra-lab в контейнер (канал ПК: session/evict/status/exec)')
    for d, (t, m) in files.items():
        put(eng, d, t, m)
    eng.sh('runuser -u user -- env HOME=%s %s --help >/dev/null' % (HOME, BIN), check=True, change=True)
    return eng.row('lab', 'ready', 'ra-lab контейнера установлен (~/.local/bin/ra-lab)')
