#!/usr/bin/env python3
"""Пользователь из своего конфига: `ra-user add user-<имя>.json` (контейнер Incus, свой Happier, выданные аккаунты).

Строго идемпотентно: существующий контейнер не пересоздаётся и не перезаписывается; чужие контейнеры не трогаются.
Аккаунты агентов — каталоги профилей админа монтируются в контейнер только для чтения (Incus disk, readonly);
учётные данные не читаются. Секреты идут только через stdin, не через argv.
"""
import hashlib
import json
import re
import sys
from pathlib import Path

NAME = re.compile(r'[a-z][a-z0-9-]{0,30}\Z')
LIMIT = re.compile(r'[0-9]+(?:\.[0-9]+)?(?:[KMGT]i?B|[KMGT]B|B)?\Z')
SECRET_REF = re.compile(r'[a-z0-9][a-z0-9._-]{0,63}\Z')
SERVER = re.compile(r'[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}\Z')
KIND = 'remoteagents-user'
FIELDS = ('kind', 'schema', 'name', 'happier', 'resources', 'projects', 'hint')
IMAGE, PROFILE, DEV = 'ra-base', 'ra-user', 'ra-acc-'
HOME = '/home/user'
UNIT = '/etc/systemd/system/ra-happier.service'
LABELS = HOME + '/.config/remoteagents/account-labels.json'
SERVICE = ('[Unit]\nDescription=RemoteAgents Happier (user)\nAfter=network-online.target\n[Service]\nType=simple\nUser=user\n'
           'Environment=HOME=' + HOME + '\nEnvironment=HAPPIER_HOME_DIR=' + HOME + '/.happier\n'
           'Environment=PATH=' + HOME + '/.local/bin:/usr/local/bin:/usr/bin:/bin\n'
           'ExecStart=' + HOME + '/.local/bin/happier daemon start-sync\nRestart=on-failure\nRestartSec=5\nUMask=0077\n'
           '[Install]\nWantedBy=multi-user.target\n')


class Error(Exception):
    pass


class Missing(Error):
    def __init__(self, name):
        super().__init__('ждёт секрет «' + name + '»')
        self.name = name


def require(ok, message):
    if not ok:
        raise Error(message)


def validate(cfg):
    require(isinstance(cfg, dict) and cfg.get('kind') == KIND and type(cfg.get('schema')) is int and cfg['schema'] == 1,
            'Нужен конфиг remoteagents-user, schema=1.')
    require(set(cfg) <= set(FIELDS), 'Неизвестное поле в конфиге пользователя.')
    require(NAME.fullmatch(str(cfg.get('name', ''))) is not None, 'name: a-z, 0-9, «-», до 31 символа.')
    h = cfg.get('happier')
    require(isinstance(h, dict) and set(h) <= {'server', 'accessKey'}, 'happier: нужен объект {server, accessKey}.')
    require(SERVER.fullmatch(str(h.get('server', 'cloud'))) is not None, 'happier.server: имя сервера Happier.')
    key = h.get('accessKey')
    require(isinstance(key, dict) and set(key) == {'secret'} and SECRET_REF.fullmatch(str(key['secret'])) is not None,
            'happier.accessKey: ссылка {"secret": "<имя>"}.')
    res = cfg.get('resources', {})
    require(isinstance(res, dict) and set(res) <= {'cpu', 'memory', 'disk'}, 'resources: cpu, memory, disk.')
    require('cpu' not in res or type(res['cpu']) is int and 1 <= res['cpu'] <= 256, 'resources.cpu: 1..256.')
    for k in ('memory', 'disk'):
        require(k not in res or LIMIT.fullmatch(str(res[k])) is not None, 'resources.' + k + ': например 2GiB.')
    projects = cfg.get('projects', [])
    require(isinstance(projects, list) and len(projects) <= 64, 'projects: список.')
    for p in projects:
        require(isinstance(p, dict) and set(p) == {'git', 'path'} and isinstance(p['git'], str) and isinstance(p['path'], str), 'projects[]: {git, path}.')
        require(re.fullmatch(r'(https://|ssh://git@|git@)[A-Za-z0-9._~:/@%+-]{3,300}', p['git']) is not None and not p['git'].startswith('-'),
                'projects[].git: https/ssh-адрес.')
        require(re.fullmatch(r'[A-Za-z0-9._/-]{1,200}', p['path']) is not None and not p['path'].startswith('/') and '..' not in p['path'].split('/'),
                'projects[].path: относительный путь внутри домашней папки.')
    return cfg


def device_name(service, profile):
    clean = re.sub(r'[^a-z0-9]+', '-', (service + '-' + profile).lower()).strip('-')[:30]
    return DEV + clean + '-' + hashlib.sha256((service + '/' + profile).encode()).hexdigest()[:6]


class Engine:
    """system — server_apply.System (run/path); accounts — agentAccounts мастер-конфига; admin_home — домашняя папка админа."""

    def __init__(self, cfg, system, accounts=(), admin_home='/root', secrets=None, host=None):
        self.cfg, self.s = validate(json.loads(json.dumps(cfg))), system
        self.name = self.cfg['name']
        self.accounts, self.admin_home, self.secrets = list(accounts), Path(admin_home), dict(secrets or {})
        self.host = host or {}
        self.rows = []
        self.server = self.cfg['happier'].get('server', 'cloud')
        self.key_path = '%s/.happier/servers/%s/access.key' % (HOME, self.server)

    # ---------- общее ----------
    def row(self, part, state, text, **fields):
        self.rows.append(dict(part='user:%s:%s' % (self.name, part), state=state, summary=text, **fields))
        return state == 'ready'

    def incus(self, *args, **kw):
        return self.s.run(['incus', *args], **kw)

    def box(self):
        """Описание контейнера из `incus list` или None."""
        out = self.incus('list', self.name, '--format', 'json', check=False)
        try:
            for c in json.loads(out.stdout or '[]') if out.returncode == 0 else []:
                if c.get('name') == self.name:
                    return c
        except (ValueError, TypeError, AttributeError):
            pass
        return None

    def sh(self, script, input=None, check=False, change=False, timeout=120):
        return self.incus('exec', self.name, '--', 'sh', '-c', script, input=input, check=check, change=change, timeout=timeout)

    def resources(self):
        users = {u['name']: u for u in self.host.get('users', [])}
        base = {**self.host.get('limits', {}), **{k: v for k, v in users.get(self.name, {}).items() if k in ('cpu', 'memory', 'disk')}}
        return {**base, **self.cfg.get('resources', {})}

    def desired_accounts(self):
        out = {}
        for a in self.accounts:
            if self.name in a.get('assignedTo', []):
                svc = module('agent_accounts').service_id(a)
                out[device_name(svc, a['id'])] = a, svc
        return out

    # ---------- части ----------
    def image(self):
        if self.incus('image', 'info', IMAGE, check=False).returncode == 0:
            return self.row('image', 'ready', 'образ ' + IMAGE + ' есть')
        return self.row('image', 'waiting', 'нет образа ' + IMAGE + ': сначала bash server/multiuser/ra-base-build.sh (через heavy)')

    def container(self, apply):
        box = self.box()
        if box is not None:
            ours = PROFILE in (box.get('profiles') or []) or (box.get('config') or {}).get('user.ra-user') == 'true'
            require(ours, 'контейнер «%s» уже есть и создан не нами (нет профиля %s): не трогаю, выберите другое имя.' % (self.name, PROFILE))
            nic = (box.get('expanded_devices') or {}).get('eth0', {})
            if nic and nic.get('security.port_isolation') != 'true':  # контейнеры не должны видеть друг друга на мосту
                if not apply:
                    return self.row('container', 'change', 'контейнер есть; будет включена изоляция порта (контейнеры друг друга не видят)')
                local = 'eth0' in (box.get('devices') or {})
                self.incus('config', 'device', 'set' if local else 'override', self.name, 'eth0', 'security.port_isolation=true', change=True)
                return self.row('container', 'ready', 'контейнер уже есть; включена изоляция порта, остальное не менялось')
            return self.row('container', 'ready', 'контейнер уже есть; не пересоздаётся и не меняется')
        if not apply:
            return self.row('container', 'change', 'будет создан из %s с профилем %s' % (IMAGE, PROFILE))
        require(self.incus('image', 'info', IMAGE, check=False).returncode == 0, 'нет образа ' + IMAGE)
        self.incus('init', IMAGE, self.name, '-p', PROFILE, change=True, timeout=300)
        res = self.resources()
        if 'cpu' in res:
            self.incus('config', 'set', self.name, 'limits.cpu', str(res['cpu']), change=True)
        if 'memory' in res:
            self.incus('config', 'set', self.name, 'limits.memory', str(res['memory']), change=True)
        if 'disk' in res:
            self.incus('config', 'device', 'override', self.name, 'root', 'size=' + str(res['disk']), change=True)
        ip = {u['name']: u.get('ip') for u in self.host.get('users', [])}.get(self.name)
        self.incus('config', 'device', 'override', self.name, 'eth0', 'security.port_isolation=true',
                   *(['ipv4.address=' + ip] if ip else []), change=True)
        self.incus('config', 'set', self.name, 'user.ra-user', 'true', change=True)
        self.incus('start', self.name, change=True)
        # Событие, не опрос: systemd сам возвращает управление, когда загрузка закончена.
        self.incus('exec', self.name, '--', 'systemctl', 'is-system-running', '--wait', check=False, timeout=180)
        return self.row('container', 'ready', 'контейнер создан и запущен')

    def happier(self, apply):
        box = self.box()
        ref = self.cfg['happier']['accessKey']
        key = self.secrets.get(ref['secret'])
        have_key = box is not None and self.sh('test -s ' + self.key_path).returncode == 0
        have_unit = box is not None and self.sh('test -f ' + UNIT).returncode == 0
        if have_key and have_unit:
            return self.row('happier', 'ready', 'ключ аккаунта Happier и служба на месте; не перезаписываются')
        if not apply or box is None:
            return self.row('happier', 'change', 'будет записан ключ аккаунта Happier и включена служба ra-happier')
        if not have_key:
            if not key:
                raise Missing(ref['secret'])
            d = self.key_path.rsplit('/', 1)[0]
            # Ключ — только через stdin; создаётся и под umask 077, и с chown на пользователя.
            self.sh('umask 077; mkdir -p %s && cat > %s && chown -R user:user %s/.happier' % (d, self.key_path, HOME), input=key, check=True, change=True)
        if not have_unit:
            self.sh('cat > %s && systemctl daemon-reload && systemctl enable --now ra-happier.service' % UNIT, input=SERVICE, check=True, change=True)
        return self.row('happier', 'ready', 'ключ аккаунта Happier и служба ra-happier настроены')

    def accounts_part(self, apply):
        box = self.box()
        want = self.desired_accounts()
        have = {n: d for n, d in ((box or {}).get('devices') or {}).items() if n.startswith(DEV)}
        notes, waiting = [], []
        add, drop = [], sorted(set(have) - set(want))
        for dev, (a, svc) in sorted(want.items()):
            src = self.admin_home / '.happier/servers/cloud/daemon/connected-services/homes' / svc / a['id']
            path = '%s/.happier/servers/%s/daemon/connected-services/homes/%s/%s' % (HOME, self.server, svc, a['id'])
            if dev in have:
                continue
            real = self.s.path(src)
            if not real.is_dir() or real.is_symlink():
                waiting.append(a['label'] + ' (профиль у админа не подключён)')
                continue
            add.append((dev, str(src), path, a['label']))
        if box is None:
            notes.append('после создания контейнера: подключить %d, снять 0' % len(want))
        if not apply or box is None:
            state = 'change' if add or drop or box is None and want else 'ready'
            text = 'выданные аккаунты: подключить %d, снять %d' % (len(add), len(drop)) + ('; ждут: ' + ', '.join(waiting) if waiting else '')
            return self.row('accounts', 'waiting' if waiting and not add and not drop and box is not None else state, text)
        for dev, src, path, _ in add:
            # shift=true: владелец профиля на хосте виден внутри под тем же uid (иначе 0700 не прочитать); readonly — запись невозможна.
            self.incus('config', 'device', 'add', self.name, dev, 'disk', 'source=' + src, 'path=' + path, 'readonly=true', 'shift=true', check=True, change=True)
        for dev in drop:
            self.incus('config', 'device', 'remove', self.name, dev, check=True, change=True)  # отозванный аккаунт; данные пользователя не затронуты
        table = {module('agent_accounts').key(a): a['label'] for a, _ in want.values()}
        text = json.dumps(table, ensure_ascii=False, sort_keys=True) + '\n'
        cur = self.sh('cat ' + LABELS)
        if cur.returncode != 0 or cur.stdout.strip() != text.strip():
            self.sh('umask 077; mkdir -p %s && cat > %s && chown -R user:user %s/.config' % (LABELS.rsplit('/', 1)[0], LABELS, HOME), input=text, check=True, change=True)
        return self.row('accounts', 'waiting' if waiting else 'ready',
                        'выданные аккаунты: подключено %d, снято %d' % (len(add), len(drop)) + ('; ждут: ' + ', '.join(waiting) if waiting else ''))

    def projects(self, apply):
        box = self.box()
        todo = []
        for p in self.cfg.get('projects', []):
            target = HOME + '/' + p['path']
            if box is None or self.sh('test -e ' + target).returncode != 0:
                todo.append((p['git'], target))
        if not todo:
            return self.row('projects', 'ready', 'проекты на месте; существующие не трогаются')
        if not apply or box is None:
            return self.row('projects', 'change', 'будут склонированы: ' + ', '.join(t for _, t in todo))
        for url, target in todo:
            self.incus('exec', self.name, '--', 'runuser', '-u', 'user', '--', 'git', 'clone', '--', url, target, check=True, change=True, timeout=900)
        return self.row('projects', 'ready', 'склонировано: %d' % len(todo))

    def part(self, name, fn):
        try:
            return fn()
        except Missing as exc:
            return self.row(name, 'waiting', str(exc), missing=[exc.name])
        except Exception as exc:
            return self.row(name, 'error', str(exc) if isinstance(exc, Error) else 'команда Incus не выполнена; вывод скрыт')

    def run(self, apply=False):
        if not self.part('image', self.image) or not self.part('container', lambda: self.container(apply)):
            return self.rows
        self.part('happier', lambda: self.happier(apply))
        self.part('accounts', lambda: self.accounts_part(apply))
        self.part('projects', lambda: self.projects(apply))
        return self.rows


def module(name):
    import importlib.util
    spec = importlib.util.spec_from_file_location(name, Path(__file__).resolve().parent / (name + '.py'))
    result = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(result)
    return result


def load(path):
    """Читает user-<имя>.json. Секреты (ключ аккаунта Happier) лежат в мастер-конфиге под его паролем: здесь только ссылка."""
    try:
        return validate(json.loads(Path(path).read_text(encoding='utf-8-sig')))
    except ValueError:
        raise Error('Конфиг пользователя: неверный JSON.') from None


def list_users(system):
    out = system.run(['incus', 'list', '--format', 'json'], check=False)
    try:
        boxes = json.loads(out.stdout or '[]') if out.returncode == 0 else []
    except ValueError:
        boxes = []
    return [(c['name'], c.get('status', '?')) for c in boxes if PROFILE in (c.get('profiles') or []) or (c.get('config') or {}).get('user.ra-user') == 'true']


def remove(system, name, confirm):
    """Снимок перед удалением; удаляется только наш контейнер, и только с подтверждением."""
    require(NAME.fullmatch(name) is not None, 'Неверное имя.')
    require(name in dict(list_users(system)), 'Контейнер «%s» не найден среди пользовательских (профиль %s): не удаляю.' % (name, PROFILE))
    require(confirm == name, 'Подтверждение: повторите имя пользователя (--confirm %s).' % name)
    snap = 'before-remove'
    system.run(['incus', 'snapshot', 'create', name, snap], check=True, change=True, timeout=600)
    # Снимок живёт у контейнера; чтобы он пережил удаление, копируем его в образ.
    alias = 'ra-removed-%s' % name
    system.run(['incus', 'publish', name + '/' + snap, '--alias', alias, '--reuse'], check=True, change=True, timeout=900)
    system.run(['incus', 'delete', '--force', name], check=True, change=True, timeout=300)
    return alias


def main(argv=None, system=None):
    import argparse
    import os
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    import server_apply as app
    system = system or app.System()
    p = argparse.ArgumentParser(prog='ra-user')
    sub = p.add_subparsers(dest='command', required=True)
    for c in ('add', 'plan'):
        a = sub.add_parser(c)
        a.add_argument('file')
        a.add_argument('--master', default=os.environ.get('RA_MASTER_CONFIG', ''), help='мастер-конфиг (agentAccounts, host)')
        a.add_argument('--secrets-stdin', action='store_true')
    sub.add_parser('list')
    r = sub.add_parser('remove')
    r.add_argument('name')
    r.add_argument('--confirm', default='')
    args = p.parse_args(argv)
    require(os.geteuid() == 0, 'Нужен root/sudo.')
    if args.command == 'list':
        for name, status in list_users(system):
            print(name, status)
        return 0
    if args.command == 'remove':
        alias = remove(system, args.name, args.confirm)
        print('удалён: %s; снимок сохранён как образ %s' % (args.name, alias))
        return 0
    require(args.master, 'Нужен --master <мастер-конфиг> (или RA_MASTER_CONFIG): оттуда выданные аккаунты и ресурсы.')
    master, secrets = app.read_input(args.master, sys.stdin, args.secrets_stdin, diagnostic=system)
    cfg = load(args.file)
    home = app.Engine(master, secrets, system).worker()[2]
    host = master.get('host', {})
    engine = Engine(cfg, system, master.get('agentAccounts', []), home, secrets, host)
    rows = engine.run(args.command == 'add')
    for row in rows:
        print('%-8s %s: %s' % (row['state'], row['part'], row['summary']))
    return 0 if all(r['state'] == 'ready' for r in rows) else 1


if __name__ == '__main__':
    sys.exit(main())
