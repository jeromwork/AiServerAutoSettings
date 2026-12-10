#!/usr/bin/env python3
"""Пользователь из своего конфига: `ra-user add user-<имя>.json` (контейнер Incus, свой Happier, выданные аккаунты).

Строго идемпотентно: существующий контейнер не пересоздаётся и не перезаписывается; чужие контейнеры не трогаются.
Аккаунты агентов (assignedTo) подключаются в Happier ЭТОГО человека (`happier connect --import` из профиля админа);
настоящий refresh-токен Codex остаётся у админа. Секреты идут только через stdin, не через argv.
"""
import base64
import hashlib
import json
import os
import re
import sys
from pathlib import Path

NAME = re.compile(r'[a-z][a-z0-9-]{0,30}\Z')
LIMIT = re.compile(r'[0-9]+(?:\.[0-9]+)?(?:[KMGT]i?B|[KMGT]B|B)?\Z')
SECRET_REF = re.compile(r'[a-z0-9][a-z0-9._-]{0,63}\Z')
SERVER = re.compile(r'[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}\Z')
KIND = 'remoteagents-user'
FIELDS = ('kind', 'schema', 'name', 'happier', 'resources', 'projects', 'hint', 'ssh', 'lan', 'disk')
SSH_KEY = re.compile(r'(ssh-ed25519|ecdsa-sha2-nistp(?:256|384|521)|ssh-rsa|sk-ssh-ed25519@openssh\.com) [A-Za-z0-9+/]{20,800}={0,3}(?: [^\x00-\x1f\x7f]{0,100})?\Z')
HOSTNAME = re.compile(r'[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?\Z')
DOMAIN = re.compile(r'(?:\*\.)?[a-z0-9]([a-z0-9._-]{0,251}[a-z0-9])?\Z')
RECOVERY = re.compile(r'(?:[A-Za-z0-9_-]{43}|[A-Z2-7]{5}(?:-[A-Z2-7]{5}){9}-[A-Z2-7]{2})\Z')
SSH_RANGE = range(22001, 22100)
STATE_DIR = '/var/lib/remoteagents/users'
LIB = '/usr/local/lib/remoteagents'
WEB_PORT = 47831
WEB_FILES = ('happier_web.py', 'happier_web_common.py', 'happier_web_release.py', 'happier_web_quotas.py',
             'happier_web_verify.cjs', 'happier_web_settings.cjs', 'happier_web_addon.js')
SSH_DEVICE = 'ra-ssh'
# sshd контейнера: мёртвые сеансы ПК (канал) выгружаются за ~45 с, пробы путей с ПК не упираются в MaxStartups. Тот же файл в ra-base-build.sh.
SSHD_LIMITS_FILE = '/etc/ssh/sshd_config.d/20-ra-limits.conf'
SSHD_LIMITS = 'ClientAliveInterval 15\nClientAliveCountMax 3\nMaxStartups 30:50:100\nLoginGraceTime 20\n'
IMAGE, PROFILE, DEV = 'ra-base', 'ra-user', 'ra-acc-'
HOME = '/home/user'
LAN_DIR = '/etc/ra-lan'
LAN_UNIT = '/etc/systemd/system/ra-lan.service'
LAN_SERVICE = ('[Unit]\nDescription=RemoteAgents LAN VPN (user)\nAfter=network-online.target\nWants=network-online.target\n'
               '[Service]\nType=simple\nExecStart=/usr/sbin/openvpn --config ' + LAN_DIR + '/client.conf --cd ' + LAN_DIR + '\n'
               'Restart=on-failure\nRestartSec=10\n[Install]\nWantedBy=multi-user.target\n')
CLOUD_SERVICES = ('openai-codex', 'antigravity')
OWNER_REFRESH = 'ra-owner-refreshes'  # вместо настоящего refresh-токена Codex в копии человека
WRAP = ('import os,sys,shutil,subprocess,tempfile\nenv,rel=sys.argv[1:3]\nd=tempfile.mkdtemp()\ntry:\n os.chmod(d,0o700)\n'
        ' p=os.path.join(d,rel);os.makedirs(os.path.dirname(p),0o700,exist_ok=True)\n'
        ' fd=os.open(p,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600);os.write(fd,sys.stdin.buffer.read());os.close(fd)\n'
        ' sys.exit(subprocess.run(sys.argv[3:],env=dict(os.environ,**{env:d}),stdin=subprocess.DEVNULL).returncode)\nfinally:\n shutil.rmtree(d,True)\n')
# Облако Happier человека его же токеном (из access.key): list — профили сервиса, delete — убрать выданный профиль.
CLOUD_JS = ("const fs=require('fs');const [a,s,p]=process.argv.slice(1);"
            "const t=JSON.parse(fs.readFileSync(process.env.HOME+'/.happier/servers/'+process.env.RA_SERVER+'/access.key','utf8')).token;"
            "const u='https://api.happier.dev/v2/connect/'+encodeURIComponent(s)+'/profiles';"
            "(async()=>{const r=a==='delete'?await fetch(u+'/'+encodeURIComponent(p)+'/credential',{method:'DELETE',headers:{Authorization:'Bearer '+t}}):await fetch(u,{headers:{Authorization:'Bearer '+t}});"
            "if(!r.ok)process.exit(2);process.stdout.write(a==='delete'?'{}':JSON.stringify(await r.json()));})().catch(()=>process.exit(3))")
UNIT = '/etc/systemd/system/ra-happier.service'
LABELS = HOME + '/.config/remoteagents/account-labels.json'
GRANTED = HOME + '/.config/remoteagents'
SERVICE = ('[Unit]\nDescription=RemoteAgents Happier (user)\nAfter=network-online.target\n[Service]\nType=simple\nUser=user\n'
           'Environment=HOME=' + HOME + '\nEnvironment=HAPPIER_HOME_DIR=' + HOME + '/.happier\n'
           'Environment=PATH=' + HOME + '/.local/bin:/usr/local/bin:/usr/bin:/bin\n'
           'ExecStart=' + HOME + '/.local/bin/happier daemon start-sync\nRestart=on-failure\nRestartSec=5\nUMask=0077\n'
           '[Install]\nWantedBy=multi-user.target\n')

# Штатное обновление токена Codex: app-server (account/read, refreshToken) сам обращается к OpenAI и пишет auth.json профиля админа.
CODEX_REFRESH = ('import json,subprocess\np=subprocess.Popen(["codex","app-server"],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,text=True)\n'
                 'def w(o):\n p.stdin.write(json.dumps(o)+"\\n");p.stdin.flush()\n'
                 'w({"id":1,"method":"initialize","params":{"clientInfo":{"name":"ra-codex-refresh","version":"1"}}})\np.stdout.readline()\n'
                 'w({"method":"initialized"})\nw({"id":2,"method":"account/read","params":{"refreshToken":True}})\n'
                 'ok=False\nfor l in p.stdout:\n try:\n  o=json.loads(l)\n except ValueError:\n  continue\n'
                 ' if o.get("id")==2:\n  ok="result" in o;break\np.kill()\nraise SystemExit(0 if ok else 1)\n')
REFRESH_MARGIN = 86400  # обновлять за сутки до конца access-токена (токен живёт ~10 суток)
REFRESH_RETRY = 900  # после неудачи (нет сети и т. п.) — одна повторная попытка через 15 минут


def jwt_exp(auth_file):
    """exp access-токена из auth.json Codex (секунды) или None."""
    try:
        token = json.loads(Path(auth_file).read_text())['tokens']['access_token']
        body = token.split('.')[1]
        return int(json.loads(base64.urlsafe_b64decode(body + '=' * (-len(body) % 4)))['exp'])
    except (OSError, ValueError, KeyError, IndexError, TypeError):
        return None


def admin_profiles(master_accounts, admin_home, servers, service):
    """[(id, каталог профиля админа)] выданных кому-либо аккаунтов сервиса Happier (openai-codex / antigravity)."""
    mod = module('agent_accounts')
    return sorted({(a['id'], str(Path(admin_home) / '.happier/servers' / srv / 'daemon/connected-services/homes' / service / a['id']))
                   for srv in servers for a in master_accounts if a.get('assignedTo') and mod.service_id(a) == service})


def usage_file(admin_home, pid):
    return str(Path(admin_home) / ('.cache/remoteagents/agy-usage-%s.json' % pid))


def master_servers(master):
    servers = set()
    for u in master.get('host', {}).get('users', []):
        try:
            servers.add(load(u['file']).get('happier', {}).get('server', 'cloud') if u.get('file') else 'cloud')
        except (Error, OSError):
            servers.add('cloud')
    return servers or {'cloud'}


def codex_auth_files(system, master, admin_home):
    return [d + '/codex/codex-home/auth.json' for _, d in admin_profiles(master.get('agentAccounts', []), admin_home, master_servers(master), 'openai-codex')]


def collect_agy_usage(system, master, admin_home):
    """Один сбор процентов Gemini на хосте по админскому профилю (аккаунт общий) → agy-usage-<профиль>.json; людям раздаёт sync-accounts."""
    import pwd
    bad = 0
    for pid, d in admin_profiles(master.get('agentAccounts', []), admin_home, master_servers(master), 'antigravity'):
        owner = pwd.getpwuid(system.path(d).stat().st_uid)
        res = system.run(['timeout', '110', 'runuser', '-u', owner.pw_name, '--', 'env', 'HOME=' + owner.pw_dir, 'PATH=' + owner.pw_dir + '/.local/bin:/usr/local/bin:/usr/bin:/bin',
                          'python3', '-I', LIB + '/server/agy_usage_scrape.py', '--gemini-home', d + '/agy', '--out', usage_file(admin_home, pid)], check=False, change=True, timeout=120)
        print('%s %s' % ('снято' if res.returncode == 0 else 'НЕ снято', pid), flush=True)
        bad += res.returncode != 0
    return 1 if bad else 0


def refresh_codex_file(system, auth_file):
    """Обновить токен одного профиля от имени его владельца; True — exp вырос."""
    import pwd
    real = system.path(auth_file)
    before = jwt_exp(real)
    owner = pwd.getpwuid(real.stat().st_uid)
    home_env = ['HOME=' + owner.pw_dir, 'CODEX_HOME=' + str(Path(auth_file).parent), 'PATH=/usr/local/bin:/usr/bin:/bin']
    res = system.run(['timeout', '90', 'runuser', '-u', owner.pw_name, '--', 'env'] + home_env + ['python3', '-I', '-c', CODEX_REFRESH], check=False, change=True, timeout=100)
    after = jwt_exp(real)
    return res.returncode == 0 and after is not None and (before is None or after > before)


def codex_refresh_loop(system, load_master, once=False, force=False):
    """Служба: спит до (exp − запас) ближайшего токена, обновляет и снова считает срок. SIGHUP — пересчитать (новый аккаунт). Без опроса."""
    import signal
    import threading
    import time
    wake = threading.Event()
    signal.signal(signal.SIGHUP, lambda *_: wake.set())
    while True:
        master, admin_home = load_master()
        deadlines, bad = [], 0
        for f in codex_auth_files(system, master, admin_home):
            exp = jwt_exp(system.path(f))
            if exp is None:
                continue
            if force or exp - REFRESH_MARGIN <= time.time():
                ok = refresh_codex_file(system, f)
                print('%s %s' % ('обновлён' if ok else 'НЕ обновлён', f.split('/openai-codex/')[1].split('/')[0]), flush=True)
                bad += not ok
                exp = jwt_exp(system.path(f)) if ok else None
                deadlines.append(exp - REFRESH_MARGIN if exp else time.time() + REFRESH_RETRY)
            else:
                deadlines.append(exp - REFRESH_MARGIN)
        if once:
            return 1 if bad else 0
        force = False
        wake.clear()
        if deadlines:
            wake.wait(max(1, min(deadlines) - time.time()))
        else:
            wake.wait()  # аккаунтов нет — ждём SIGHUP от apply


class Error(Exception):
    pass


class Missing(Error):
    def __init__(self, name):
        super().__init__('ждёт секрет «' + name + '»')
        self.name = name


def require(ok, message):
    if not ok:
        raise Error(message)


def validate_lan(lan):
    """Своя ЛВС человека (по умолчанию её нет). mode: server — VPN в его контейнере; pc — через его ПК; none — выключена."""
    require(isinstance(lan, dict) and set(lan) <= {'mode', 'hosts', 'subnets', 'domains', 'vpn'}, 'lan: mode, hosts, subnets, domains, vpn.')
    require(lan.get('mode', 'server') in ('server', 'pc', 'none'), 'lan.mode: server, pc или none.')
    hosts = lan.get('hosts', [])
    require(isinstance(hosts, list) and len(hosts) <= 16, 'lan.hosts: список до 16.')
    for h in hosts:
        require(isinstance(h, dict) and set(h) <= {'name', 'host', 'port'} and isinstance(h.get('host'), str) and HOSTNAME.fullmatch(h['host']) is not None,
                'lan.hosts[]: {name, host, port}.')
        require('name' not in h or isinstance(h['name'], str) and re.fullmatch(r'[A-Za-z0-9._-]{1,64}', h['name']) is not None, 'lan.hosts[].name: латиница, цифры, «._-».')
        require('port' not in h or type(h['port']) is int and 1 <= h['port'] <= 65535, 'lan.hosts[].port: 1..65535.')
    subnets = lan.get('subnets', [])
    require(isinstance(subnets, list) and len(subnets) <= 64 and all(isinstance(x, str) for x in subnets), 'lan.subnets: список подсетей.')
    lan_vpn = module('lan_vpn')
    try:
        lan_vpn.networks(subnets)  # только IPv4 RFC1918
    except Exception as exc:
        raise Error('lan.subnets: ' + str(exc)) from None
    domains = lan.get('domains', [])
    require(isinstance(domains, list) and len(domains) <= 64 and all(isinstance(x, str) and DOMAIN.fullmatch(x) for x in domains), 'lan.domains: список доменов.')
    vpn = lan.get('vpn')
    require(vpn is None or isinstance(vpn, dict) and set(vpn) == {'secret'} and SECRET_REF.fullmatch(str(vpn['secret'])) is not None,
            'lan.vpn: ссылка {"secret": "<имя>"} на профиль OpenVPN в секретах мастер-конфига.')
    return lan


def validate(cfg):
    require(isinstance(cfg, dict) and cfg.get('kind') == KIND and type(cfg.get('schema')) is int and cfg['schema'] == 1,
            'Нужен конфиг remoteagents-user, schema=1.')
    require(set(cfg) <= set(FIELDS), 'Неизвестное поле в конфиге пользователя.')
    require(NAME.fullmatch(str(cfg.get('name', ''))) is not None, 'name: a-z, 0-9, «-», до 31 символа.')
    h = cfg.get('happier', {})
    require(isinstance(h, dict) and set(h) <= {'server', 'accessKey'}, 'happier: объект {server, accessKey}.')
    require(SERVER.fullmatch(str(h.get('server', 'cloud'))) is not None, 'happier.server: имя сервера Happier.')
    key = h.get('accessKey')  # нет ключа в конфиге — аккаунт создаётся на сервере при `ra-user add`
    require(key is None or isinstance(key, dict) and set(key) == {'secret'} and SECRET_REF.fullmatch(str(key['secret'])) is not None,
            'happier.accessKey: ссылка {"secret": "<имя>"}.')
    ssh = cfg.get('ssh', {})
    require(isinstance(ssh, dict) and set(ssh) <= {'port', 'keys'}, 'ssh: port, keys.')
    require('port' not in ssh or type(ssh['port']) is int and 1024 <= ssh['port'] <= 65535, 'ssh.port: 1024..65535.')
    keys = ssh.get('keys', [])
    require(isinstance(keys, list) and len(keys) <= 16 and all(isinstance(k, str) and SSH_KEY.fullmatch(k.strip()) for k in keys),
            'ssh.keys: публичные ключи вида «ssh-ed25519 AAAA… комментарий», без опций.')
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
    if 'lan' in cfg:
        validate_lan(cfg['lan'])
    disk = cfg.get('disk', {})
    require(isinstance(disk, dict) and set(disk) <= {'folders'}, 'disk: {folders}.')
    folders = disk.get('folders', [])
    require(isinstance(folders, list) and len(folders) <= 256 and all(isinstance(f, str) and re.fullmatch(r'[A-Za-z0-9._-]{1,100}', f) and f not in ('.', '..') for f in folders),
            'disk.folders: список ID папок Диска (буквы, цифры, «._-»).')
    return cfg


def device_name(service, profile):
    clean = re.sub(r'[^a-z0-9]+', '-', (service + '-' + profile).lower()).strip('-')[:30]
    return DEV + clean + '-' + hashlib.sha256((service + '/' + profile).encode()).hexdigest()[:6]


class Engine:
    """system — server_apply.System (run/path); accounts — agentAccounts мастер-конфига; admin_home — домашняя папка админа."""

    def __init__(self, cfg, system, accounts=(), admin_home='/root', secrets=None, host=None, master_path=''):
        self.cfg, self.s = validate(json.loads(json.dumps(cfg))), system
        self.name = self.cfg['name']
        self.accounts, self.admin_home, self.secrets = list(accounts), Path(admin_home), dict(secrets or {})
        self.host = host or {}
        self.master_path = master_path
        self.rows = []
        self.server = self.cfg.get('happier', {}).get('server', 'cloud')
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
            want_ip = {u['name']: u.get('ip') for u in self.host.get('users', [])}.get(self.name)
            if nic and want_ip and nic.get('ipv4.address') != want_ip:  # постоянный адрес из конфига (был DHCP): закрепляем
                if not apply:
                    return self.row('container', 'change', 'контейнер есть; будет закреплён адрес %s' % want_ip)
                local = 'eth0' in (box.get('devices') or {})
                self.incus('config', 'device', 'set' if local else 'override', self.name, 'eth0', 'ipv4.address=' + want_ip,
                           *([] if nic.get('security.port_isolation') == 'true' else ['security.port_isolation=true']), change=True)
                return self.row('container', 'ready', 'контейнер уже есть; закреплён адрес %s (остальное не менялось)' % want_ip)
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

    # ---------- состояние на хосте (0600, у root): порт ssh и откуда ключ Happier ----------
    def state_file(self, name=None):
        return '%s/%s/state.json' % (STATE_DIR, name or self.name)

    def state(self, name=None):
        return self.s.read(self.state_file(name), {}) or {}

    def save_state(self, **fields):
        data = {**self.state(), **fields}
        self.s.path(STATE_DIR + '/' + self.name).mkdir(parents=True, exist_ok=True, mode=0o700)
        self.s.write(self.state_file(), json.dumps(data, sort_keys=True) + '\n', 0o600)

    def generated_key(self):
        """Ключ нового аккаунта: создаётся один раз на сервере, лежит у root 0600; повтор отдаёт тот же."""
        path = '%s/%s/happier.key' % (STATE_DIR, self.name)
        real = self.s.path(path)
        if real.is_file() and not real.is_symlink():
            return real.read_text().strip()
        raw = os.urandom(32)
        text = '-'.join(re.findall(r'.{1,5}', base64.b32encode(raw).decode().rstrip('=')))  # как показывает приложение Happier
        real.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        self.s.write(path, text + '\n', 0o600)
        return text

    def push(self, dest, text, mode='644'):
        """Файл в контейнер через stdin; True, если содержимое поменялось."""
        cur = self.sh('cat ' + dest)
        if cur.returncode == 0 and cur.stdout == text:
            return False
        self.sh('umask 022; mkdir -p %s && cat > %s && chmod %s %s' % (dest.rsplit('/', 1)[0], dest, mode, dest), input=text, check=True, change=True)
        return True

    def happier(self, apply):
        box = self.box()
        ref = self.cfg.get('happier', {}).get('accessKey')
        have_key = box is not None and self.sh('test -s ' + self.key_path).returncode == 0
        have_unit = box is not None and self.sh('test -f ' + UNIT).returncode == 0
        if have_key and have_unit:
            return self.row('happier', 'ready', 'аккаунт Happier и служба на месте; не перезаписываются')
        if not apply or box is None:
            return self.row('happier', 'change', 'будет ' + ('записан ключ аккаунта Happier' if ref else 'создан аккаунт Happier') + ' и включена служба ra-happier')
        if not have_key:
            if ref:
                key = self.secrets.get(ref['secret'])
                if not key:
                    raise Missing(ref['secret'])
                self.save_state(happier=dict(source='config', secret=ref['secret']))
            else:
                key = self.generated_key()
                self.save_state(happier=dict(source='generated', secret='happier-access-key-' + self.name))
            if RECOVERY.fullmatch(key.strip()):
                # Вход ключом восстановления (создаёт аккаунт, если его ещё нет); ключ — только через stdin.
                src = (Path(__file__).resolve().parent / 'user_account.mjs').read_text()
                self.push(LIB + '/user_account.mjs', src)
                self.incus('exec', self.name, '--', 'runuser', '-u', 'user', '--', 'env', 'HOME=' + HOME, 'node', LIB + '/user_account.mjs',
                           input=json.dumps({'key': key.strip()}), check=True, change=True, timeout=120)
                self.sh('chown -R user:user %s/.happier' % HOME, check=True, change=True)
            else:  # прежний формат: в секрете лежит готовое содержимое access.key
                d = self.key_path.rsplit('/', 1)[0]
                self.sh('umask 077; mkdir -p %s && cat > %s && chown -R user:user %s/.happier' % (d, self.key_path, HOME), input=key, check=True, change=True)
        if not have_unit:
            self.sh('cat > %s && systemctl daemon-reload && systemctl enable --now ra-happier.service' % UNIT, input=SERVICE, check=True, change=True)
        elif not have_key:
            self.sh('systemctl restart ra-happier.service', check=True, change=True)  # служба уже была, а вход появился только что
        return self.row('happier', 'ready', 'аккаунт Happier и служба ra-happier настроены')

    def ssh_port(self):
        want = self.cfg.get('ssh', {}).get('port')
        if want:
            return want
        have = self.state().get('ssh', {}).get('port')
        if have:
            return have
        busy = set()
        base = self.s.path(STATE_DIR)
        for f in base.glob('*/state.json') if base.is_dir() else []:
            try:
                busy.add(json.loads(f.read_text()).get('ssh', {}).get('port'))
            except (OSError, ValueError, AttributeError):
                pass
        out = self.s.run(['ss', '-Hltn'], check=False).stdout or ''
        busy.update(int(m) for m in re.findall(r':(\d+)\s', out))
        for port in SSH_RANGE:
            if port not in busy:
                return port
        raise Error('нет свободного порта ssh в диапазоне %d..%d' % (SSH_RANGE[0], SSH_RANGE[-1]))

    def ssh(self, apply):
        """sshd контейнера + порт хоста (Incus proxy на 22 контейнера) + ключи ПК в authorized_keys КОНТЕЙНЕРА."""
        box = self.box()
        keys = [k.strip() for k in self.cfg.get('ssh', {}).get('keys', [])]
        dev = ((box or {}).get('devices') or {}).get(SSH_DEVICE, {})
        port = self.ssh_port() if apply or dev or self.state().get('ssh') or self.cfg.get('ssh', {}).get('port') else None
        listen = 'tcp:0.0.0.0:%s' % port
        proxy_ok = box is not None and dev.get('listen') == listen and dev.get('connect') == 'tcp:127.0.0.1:22'
        cur = self.sh('cat %s/.ssh/authorized_keys' % HOME) if box is not None else None
        have = [x.strip() for x in (cur.stdout if cur is not None and cur.returncode == 0 else '').splitlines()]
        missing = [k for k in keys if k not in have]
        sshd_ok = box is not None and self.sh('systemctl is-active --quiet ssh').returncode == 0
        limits = self.sh('cat ' + SSHD_LIMITS_FILE) if box is not None else None
        limits_ok = limits is not None and limits.returncode == 0 and limits.stdout == SSHD_LIMITS
        if proxy_ok and not missing and sshd_ok and limits_ok:
            return self.row('ssh', 'ready', 'вход по ssh: порт %s, ключей добавлено 0' % port)
        if not apply or box is None:
            return self.row('ssh', 'change', 'будет включён вход по ssh в контейнер (порт хоста %s)' % (port or 'из диапазона'))
        if not sshd_ok:
            self.sh('systemctl enable --now ssh', check=True, change=True)
        if not limits_ok:
            self.push(SSHD_LIMITS_FILE, SSHD_LIMITS)
            self.sh('systemctl reload ssh', change=True)
        if missing:
            text = '\n'.join([x for x in have if x] + missing) + '\n'
            self.sh('umask 077; mkdir -p %s/.ssh && cat > %s/.ssh/authorized_keys && chown -R user:user %s/.ssh' % (HOME, HOME, HOME), input=text, check=True, change=True)
        if not proxy_ok:
            verb = 'set' if dev else 'add'
            args = ['listen=' + listen, 'connect=tcp:127.0.0.1:22'] if dev else ['proxy', 'listen=' + listen, 'connect=tcp:127.0.0.1:22']
            self.incus('config', 'device', verb, self.name, SSH_DEVICE, *args, check=True, change=True)
        self.save_state(ssh=dict(port=port))
        return self.row('ssh', 'ready', 'вход по ssh: порт %s, ключей добавлено %d' % (port, len(missing)))

    def pc_bridge(self, apply):
        """Мост к ПК хозяина: общий скрипт хоста (ключ контейнера, Host pc, pc-setup.ps1, инструкции агентам). Нет скрипта — пропуск."""
        script = '/usr/local/sbin/ra-pc-bridge-apply'
        if not apply or not self.s.path(script).exists() or self.box() is None:
            return None
        out = self.s.run([script, self.name, '--user', 'user'], check=False, timeout=120)
        require(out.returncode == 0, 'мост к ПК не применён (ra-pc-bridge-apply).')
        return self.row('pcbridge', 'ready', 'мост к ПК: ключ контейнера и pc-setup.ps1 на месте')

    def web(self, apply):
        """Свой Happier-веб в контейнере: 127.0.0.1:47831 контейнера (ПК пробрасывает его через ssh)."""
        box = self.box()
        src = Path(__file__).resolve().parent
        entry = LIB + '/server/happier_web.py'
        unit = ('[Unit]\nDescription=RemoteAgents Happier Web (user)\nAfter=network-online.target\n[Service]\nType=simple\nUser=user\n'
                'Environment=HOME=' + HOME + '\nExecStart=/usr/bin/python3 -I ' + entry + ' serve\n'
                # Готовность — событие systemd: start возвращается, когда веб ответил на health (curl ждёт открытия порта; потолок TimeoutStartSec).
                'ExecStartPost=/usr/bin/curl -fsS -m 5 --retry-connrefused --retry-all-errors --retry 60 --retry-delay 1 --noproxy "*" -o /dev/null http://127.0.0.1:' + str(WEB_PORT) + '/_remoteagents/health\nTimeoutStartSec=90\nRestart=on-failure\nRestartSec=3\nUMask=0077\n'
                '[Install]\nWantedBy=multi-user.target\n')
        upd = ('[Unit]\nDescription=Update signed Happier Web UI (user)\n[Service]\nType=oneshot\nUser=user\nEnvironment=HOME=' + HOME + '\n'
               'ExecStart=/usr/bin/python3 -I ' + entry + ' update\nTimeoutStartSec=15min\nUMask=0077\n')
        timer = '[Unit]\nDescription=Update Happier Web UI\n[Timer]\nOnBootSec=10m\nOnUnitInactiveSec=6h\nRandomizedDelaySec=5m\n[Install]\nWantedBy=timers.target\n'
        files = {LIB + '/server/' + n: (src / n).read_text() for n in WEB_FILES}
        files.update({'/etc/systemd/system/ra-happier-web.service': unit, '/etc/systemd/system/ra-happier-web-update.service': upd,
                      '/etc/systemd/system/ra-happier-web-update.timer': timer})
        if box is not None:
            same = all((lambda r: r.returncode == 0 and r.stdout == t)(self.sh('cat ' + d)) for d, t in files.items())
            installed = self.sh('runuser -u user -- env HOME=%s python3 -I %s installed' % (HOME, entry)).returncode == 0
            active = self.sh('systemctl is-active --quiet ra-happier-web').returncode == 0
            if same and installed and active:
                return self.row('web', 'ready', 'Happier-веб контейнера на месте (127.0.0.1:%d)' % WEB_PORT)
        if not apply or box is None:
            return self.row('web', 'change', 'будет установлен свой Happier-веб на 127.0.0.1:%d контейнера' % WEB_PORT)
        changed = [self.push(d, t) for d, t in files.items()]
        self.sh('systemctl daemon-reload', check=True, change=any(changed))
        if self.sh('runuser -u user -- env HOME=%s python3 -I %s installed' % (HOME, entry)).returncode != 0:
            self.sh('runuser -u user -- env HOME=%s python3 -I %s update' % (HOME, entry), check=True, change=True, timeout=900)
        self.sh('systemctl enable --now ra-happier-web.service ra-happier-web-update.timer', check=True, change=True, timeout=120)
        if any(changed[:len(WEB_FILES)]) or changed[len(WEB_FILES)]:
            self.sh('systemctl restart ra-happier-web.service', change=True, timeout=120)
        # Событие, а не опрос: systemd уже вернул управление; один запрос с тайм-аутом.
        ok = self.sh('curl -fsS -m 15 --noproxy "*" http://127.0.0.1:%d/_remoteagents/health >/dev/null' % WEB_PORT, timeout=40).returncode == 0
        require(ok, 'Happier-веб контейнера не ответил на health.')
        return self.row('web', 'ready', 'Happier-веб контейнера установлен (127.0.0.1:%d)' % WEB_PORT)

    # ---------- выданные аккаунты: подключение в Happier ЭТОГО человека ----------
    def grant_source(self, a, svc):
        """(содержимое для импорта, отпечаток) из профиля админа; None — профиль у админа не подключён.

        Codex вращает refresh-токен: настоящий остаётся только у админа (его Happier — единственный, кто обновляет),
        человеку уходит копия с заглушкой вместо refresh-токена, а свежий access-токен — при каждом обновлении у админа
        (systemd path-юнит, событие). Google (agy) refresh-токены не вращает: копия целиком, человек обновляет сам."""
        root = self.s.path(self.admin_home / '.happier/servers' / self.server / 'daemon/connected-services/homes' / svc / a['id'])
        try:
            if svc == 'openai-codex':
                data = json.loads((root / 'codex/codex-home/auth.json').read_text())
                tokens = data.get('tokens') if isinstance(data.get('tokens'), dict) else {}
                fp = hashlib.sha256(str(tokens.get('access_token')).encode()).hexdigest()
                for holder in (data, tokens):
                    if 'refresh_token' in holder:
                        holder['refresh_token'] = OWNER_REFRESH
                return json.dumps(data), fp
            if svc == 'antigravity':
                text = (root / 'agy/antigravity-cli/antigravity-oauth-token').read_text()
                token = json.loads(text)
                token = token.get('token', token) if isinstance(token, dict) else {}
                return text, hashlib.sha256(str(token.get('refresh_token')).encode()).hexdigest()
        except (OSError, ValueError, AttributeError):
            return None
        raise Error('выдача аккаунтов сервиса «%s» не поддерживается (codex и gemini/agy)' % svc)

    def cloud(self, action, svc='', profile=''):
        """Профили connected-services в аккаунте Happier человека (JSON из контейнера) или delete одного."""
        out = self.incus('exec', self.name, '--', 'runuser', '-u', 'user', '--', 'env', 'HOME=' + HOME, 'RA_SERVER=' + self.server,
                         'node', '-e', CLOUD_JS, action, svc, profile, check=False, change=action == 'delete', timeout=60)
        require(out.returncode == 0, 'облако Happier человека недоступно (%s)' % action)
        return json.loads(out.stdout or '{}')

    def provider_clis(self, services):
        """Для выданного аккаунта нужен CLI провайдера: libatomic1 (codex) и управляемая установка Happier (идемпотентно)."""
        names = {'openai-codex': 'codex', 'antigravity': 'agy'}
        if 'openai-codex' in services and self.sh('dpkg -s libatomic1 >/dev/null 2>&1').returncode != 0:
            self.sh('DEBIAN_FRONTEND=noninteractive apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq libatomic1', check=True, change=True, timeout=300)
        for svc in sorted(services):
            self.sh('runuser -u user -- env HOME=%s %s/.local/bin/happier install provider %s' % (HOME, HOME, names[svc]), check=True, change=True, timeout=300)

    def accounts_part(self, apply):
        box = self.box()
        everything = self.desired_accounts()
        # Codex и Gemini(agy) — в Happier человека; остальное (claude) — прежняя схема: профиль админа монтируется только для чтения
        want = {s + '/' + a['id']: (a, s) for a, s in everything.values() if s in CLOUD_SERVICES}
        mounts = {dev: v for dev, v in everything.items() if v[1] not in CLOUD_SERVICES}
        have_mounts = {n: d for n, d in ((box or {}).get('devices') or {}).items() if n.startswith(DEV)}
        old = sorted(set(have_mounts) - set(mounts))
        add_mounts, waiting = [], []
        for dev, (a, svc) in sorted(mounts.items()):
            src = self.admin_home / '.happier/servers/cloud/daemon/connected-services/homes' / svc / a['id']
            real = self.s.path(src)
            if dev in have_mounts:
                continue
            if not real.is_dir() or real.is_symlink():
                waiting.append(a['label'] + ' (профиль у админа не подключён)')
                continue
            add_mounts.append((dev, str(src), '%s/.happier/servers/%s/daemon/connected-services/homes/%s/%s' % (HOME, self.server, svc, a['id'])))
        granted = dict(self.state().get('granted', {}))
        add, drop = [], sorted(set(granted) - set(want))
        online = box is not None and self.sh('test -s ' + self.key_path).returncode == 0
        have = {}
        if online and (want or granted):
            have = {s: set(p['profileId'] for p in self.cloud('list', s).get('profiles', [])) for s in {s for _, s in want.values()} | {k.split('/')[0] for k in granted}}
        for k, (a, svc) in sorted(want.items()):
            got = self.grant_source(a, svc)
            if got is None:
                waiting.append(a['label'] + ' (профиль у админа не подключён)')
            elif (granted.get(k) != got[1] or a['id'] not in have.get(svc, ())
                  or online and self.sh('test -s %s/granted/%s/%s.json' % (GRANTED, svc, a['id'])).returncode != 0):
                add.append((k, a, svc, got))
        waiting_text = '; ждут: ' + ', '.join(waiting) if waiting else ''
        if box is not None and not online and (want or granted):  # (вход нужен только для выдачи в Happier)
            return self.row('accounts', 'waiting', 'выданные аккаунты: ждёт вход в Happier человека')
        text = 'выданные аккаунты: подключить/обновить %d, снять %d' % (len(add) + len(add_mounts), len(drop) + len(old))
        if not apply or box is None:
            return self.row('accounts', 'change' if add or add_mounts or drop or old or box is None and (want or mounts) else 'ready', text + waiting_text)
        for dev in old:
            self.incus('config', 'device', 'remove', self.name, dev, check=True, change=True)  # отозванный или переведённый в Happier человека
        for dev, src, path in add_mounts:
            # shift=true: владелец профиля на хосте виден внутри под тем же uid; readonly — запись невозможна.
            self.incus('config', 'device', 'add', self.name, dev, 'disk', 'source=' + src, 'path=' + path, 'readonly=true', 'shift=true', check=True, change=True)
        if old and want:  # точки монтирования, созданные Incus под root, мешают Happier человека
            self.sh('chown -R user:user %s/.happier' % HOME, change=True)
        if add:
            self.provider_clis({svc for _, _, svc, _ in add})
        for k, a, svc, (payload, fp) in add:
            cmd = ['exec', self.name, '--', 'runuser', '-u', 'user', '--', 'env', 'HOME=' + HOME, 'python3', '-I', '-c', WRAP]
            if svc == 'openai-codex':
                cmd += ['CODEX_HOME', 'auth.json', HOME + '/.local/bin/happier', 'connect', 'codex', '--profile', a['id'], '--import', '--source', 'native']
            else:
                cmd += ['GEMINI_HOME', 'antigravity-cli/antigravity-oauth-token', HOME + '/.local/bin/happier', 'connect', 'agy', '--profile', a['id'], '--import', '--source', 'cli']
            res = self.incus(*cmd, input=payload, check=False, change=True, timeout=120)
            require(res.returncode == 0, a['label'] + ': подключение к Happier человека не удалось (вывод скрыт)')
            # копия для полосок расхода веба (до первого запуска сессии Happier профиль не материализован); 0600, владелец — человек
            self.sh('umask 077; d=%s/granted/%s; mkdir -p $d && cat > $d/%s.json && chown -R user:user %s/.config' % (GRANTED, svc, a['id'], HOME),
                    input=payload, check=True, change=True)
            granted[k] = fp
        for k in drop:
            svc, pid = k.split('/', 1)
            self.cloud('delete', svc, pid)
            self.sh('rm -rf %s/.happier/servers/%s/daemon/connected-services/homes/%s/%s' % (HOME, self.server, svc, pid), change=True)
            self.sh('rm -f %s/granted/%s/%s.json' % (GRANTED, svc, pid), change=True)
            granted.pop(k, None)
        if add or drop:
            self.save_state(granted=granted)
        if add:  # новый срок токена — служба обновления пересчитывает дедлайн
            self.s.run(['systemctl', 'reload', 'ra-codex-refresh.service'], check=False)
        self.sync_units()
        self.usage_copy()
        table = {module('agent_accounts').key(a): a['label'] for a, _ in everything.values()}
        text = json.dumps(table, ensure_ascii=False, sort_keys=True) + '\n'
        cur = self.sh('cat ' + LABELS)
        if cur.returncode != 0 or cur.stdout.strip() != text.strip():
            self.sh('umask 077; mkdir -p %s && cat > %s && chown -R user:user %s/.config' % (LABELS.rsplit('/', 1)[0], LABELS, HOME), input=text, check=True, change=True)
        return self.row('accounts', 'waiting' if waiting else 'ready',
                        'выданные аккаунты: подключено/обновлено %d, снято %d' % (len(add) + len(add_mounts), len(drop) + len(old)) + waiting_text)

    def sync_units(self):
        """События вместо таймеров: обновился токен Codex у админа или снят свежий остаток Gemini → systemd запускает `ra-user sync-accounts`.
        Единственное, что идёт по таймеру, — снятие остатка Gemini (у провайдера нет события; как на 109), раз в 10 минут."""
        if not self.master_path:
            return False
        servers = [self.server]
        codex = [d + '/codex/codex-home/auth.json' for _, d in admin_profiles(self.accounts, self.admin_home, servers, 'openai-codex')]
        agy = admin_profiles(self.accounts, self.admin_home, servers, 'antigravity')
        files = codex + [usage_file(self.admin_home, pid) for pid, _ in agy]
        if not files:
            return False
        path = ('[Unit]\nDescription=RemoteAgents: свежий токен Codex и остаток Gemini админа людям\n[Path]\n' + ''.join('PathChanged=%s\n' % f for f in files)
                + 'Unit=ra-accounts-sync.service\n[Install]\nWantedBy=multi-user.target\n')
        service = ('[Unit]\nDescription=RemoteAgents: выдача аккаунтов людям\n[Service]\nType=oneshot\nExecStart=/usr/local/bin/ra-user sync-accounts --master '
                   + self.master_path + '\nTimeoutStartSec=10min\n')
        units = [('ra-accounts-sync.path', path), ('ra-accounts-sync.service', service)]
        if codex:
            units.append(('ra-codex-refresh.service', '[Unit]\nDescription=RemoteAgents: обновление токена Codex админа к сроку (по exp, без опроса)\nAfter=network-online.target\n'
                          '[Service]\nType=simple\nExecStart=/usr/local/bin/ra-user codex-refresh --master ' + self.master_path
                          + '\nExecReload=/bin/kill -HUP $MAINPID\nRestart=on-failure\nRestartSec=30\n[Install]\nWantedBy=multi-user.target\n'))
        if agy:
            if self.s.run(['which', 'tmux'], check=False).returncode:
                self.s.run(['apt-get', 'install', '-y', '--no-install-recommends', 'tmux'], check=True, change=True, timeout=300)
            units += [('ra-agy-usage.service', '[Unit]\nDescription=RemoteAgents: остаток Gemini по профилю админа\n[Service]\nType=oneshot\nExecStart=/usr/local/bin/ra-user agy-usage --master '
                       + self.master_path + '\nTimeoutStartSec=5min\n'),
                      ('ra-agy-usage.timer', '[Unit]\nDescription=RemoteAgents: остаток Gemini раз в 10 минут\n[Timer]\nOnBootSec=2m\nOnUnitInactiveSec=10m\n[Install]\nWantedBy=timers.target\n')]
        changed = {name: bool(self.s.write('/etc/systemd/system/' + name, text, 0o644)) for name, text in units}
        if any(changed.values()):
            self.s.run(['systemctl', 'daemon-reload'], check=True, change=True)
        for name in ('ra-accounts-sync.path', 'ra-codex-refresh.service', 'ra-agy-usage.timer'):
            if name in changed:
                self.s.run(['systemctl', 'enable', '--now', name], check=False, change=changed[name])
        if changed.get('ra-codex-refresh.service'):
            self.s.run(['systemctl', 'restart', 'ra-codex-refresh.service'], check=False, change=True)
        return any(changed.values())

    def usage_copy(self):
        """Остаток Gemini: снимок хоста (ra-agy-usage) → ~/.cache/remoteagents/agy-usage.json человека; по нему полоски его веба."""
        mine = sorted(a['id'] for a, svc in self.desired_accounts().values() if svc == 'antigravity')
        if not mine:
            return False
        src = self.s.path(usage_file(self.admin_home, mine[0]))
        try:
            text = src.read_text()
            json.loads(text)
        except (OSError, ValueError):
            return False
        dest = HOME + '/.cache/remoteagents/agy-usage.json'
        if self.sh('cat ' + dest).stdout == text:
            return False
        self.sh('umask 077; mkdir -p %s && cat > %s && chown -R user:user %s/.cache' % (dest.rsplit('/', 1)[0], dest, HOME), input=text, check=True, change=True)
        return True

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

    # ---------- своя ЛВС: OpenVPN внутри контейнера ----------
    def lan_profile(self):
        """(клиентский конфиг OpenVPN, подсети) из секрета человека; наружу ничего не печатается."""
        lan = self.cfg.get('lan') or {}
        ref = lan['vpn']['secret']
        if ref not in self.secrets:
            raise Missing(ref)
        raw = self.secrets[ref]
        auth = None
        if isinstance(raw, dict):
            require(set(raw) <= {'profile', 'username', 'password'} and isinstance(raw.get('profile'), str), 'секрет ЛВС: строка профиля или {profile, username, password}.')
            auth = (raw['username'], raw['password']) if 'username' in raw or 'password' in raw else None
            raw = raw['profile']
        require(isinstance(raw, str) and raw.strip(), 'секрет ЛВС пуст.')
        lv = module('lan_vpn')
        try:
            text, nets, _ = lv.import_client('lan', None, auth=auth, text=raw)
            subnets = lv.networks(list(nets) + list(lan.get('subnets', [])))
        except lv.Error as exc:
            raise Error('профиль ЛВС: ' + str(exc)) from None
        require(subnets, 'для ЛВС нет подсетей: укажите lan.subnets или route в профиле.')
        # Хостовые hook и журнал заменяются своими: маршруты в контейнере ставит route-up.sh, журнал — journald.
        keep = [l for l in text.splitlines() if not l.startswith(('route-up ', 'log ', 'script-security '))]
        keep += ['script-security 2', 'route-up "%s/route-up.sh"' % LAN_DIR]
        script = '#!/bin/sh\n' + ''.join('ip route replace %s dev "$dev"\n' % n for n in subnets)
        return {LAN_DIR + '/client.conf': ('\n'.join(keep) + '\n', '600'), LAN_DIR + '/route-up.sh': (script, '755'), LAN_UNIT: (LAN_SERVICE, '644')}

    def lan_part(self, apply):
        box = self.box()
        lan = self.cfg.get('lan') or {}
        want = lan.get('mode', 'server') == 'server' and bool(lan.get('vpn'))
        present = box is not None and self.sh('test -e ' + LAN_UNIT).returncode == 0
        if not want:
            if not present:
                return self.row('lan', 'ready', 'ЛВС в контейнере не настроена: ничего не поднято')
            if not apply:
                return self.row('lan', 'change', 'будет снято VPN ЛВС из контейнера')
            self.sh('systemctl disable --now ra-lan.service; rm -rf %s %s; systemctl daemon-reload' % (LAN_DIR, LAN_UNIT), change=True)
            return self.row('lan', 'ready', 'VPN ЛВС снято из контейнера')
        files = self.lan_profile()
        if box is None:
            return self.row('lan', 'change', 'после создания контейнера: будет поднято своё VPN ЛВС')
        has_bin = self.sh('command -v openvpn >/dev/null').returncode == 0
        same = has_bin and all((lambda r: r.returncode == 0 and r.stdout == t)(self.sh('cat ' + d)) for d, (t, _) in files.items())
        if same and self.sh('systemctl is-active --quiet ra-lan').returncode == 0:
            return self.row('lan', 'ready', 'VPN ЛВС контейнера на месте')
        if not apply:
            return self.row('lan', 'change', 'будет поднято своё VPN ЛВС в контейнере')
        if not has_bin:
            self.sh('DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends openvpn', check=True, change=True, timeout=600)
        changed = [self.push(d, t, m) for d, (t, m) in files.items()]
        self.sh('systemctl daemon-reload', check=True, change=any(changed))
        self.sh('systemctl enable --now ra-lan.service', check=True, change=True, timeout=60)  # дальше OpenVPN/systemd сами переподключают
        if any(changed):
            self.sh('systemctl restart ra-lan.service', change=True, timeout=60)
        return self.row('lan', 'ready', 'VPN ЛВС контейнера запущено (подключение к ЛВС — событиями OpenVPN/systemd)')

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
        self.part('ssh', lambda: self.ssh(apply))
        self.part('pcbridge', lambda: self.pc_bridge(apply))
        self.part('lab', lambda: module('ra_user_lab').part(self, apply))
        self.part('web', lambda: self.web(apply))
        self.part('accounts', lambda: self.accounts_part(apply))
        self.part('projects', lambda: self.projects(apply))
        self.part('lan', lambda: self.lan_part(apply))
        self.part('disk', lambda: module('ra_disk').part(self, apply))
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


def show(system, name, address='', with_secrets=False):
    """Всё для конфига ПК: адрес, порт, host key контейнера, логин, ссылка на секрет Happier (значение — только with_secrets)."""
    require(NAME.fullmatch(name) is not None, 'Неверное имя.')
    require(name in dict(list_users(system)), 'Контейнер «%s» не найден среди пользовательских.' % name)
    state = system.read('%s/%s/state.json' % (STATE_DIR, name), {}) or {}
    port = state.get('ssh', {}).get('port')
    require(port, 'У «%s» ещё нет порта ssh: сначала ra-user add.' % name)
    pub = system.run(['incus', 'exec', name, '--', 'cat', '/etc/ssh/ssh_host_ed25519_key.pub'], check=False)
    host_key = ' '.join((pub.stdout or '').split()[:2]) if pub.returncode == 0 else ''
    require(host_key.startswith('ssh-ed25519 '), 'У контейнера нет host key (sshd не поднимался).')
    h = state.get('happier', {})
    key = {'secret': h.get('secret', 'happier-access-key-' + name), 'source': h.get('source', '?')}
    if with_secrets:
        f = system.path('%s/%s/happier.key' % (STATE_DIR, name))
        key['value'] = f.read_text().strip() if f.is_file() and not f.is_symlink() else None  # ключ из конфига — в секретах мастер-конфига
    return {'name': name, 'address': address, 'port': port, 'login': 'user', 'hostKey': host_key,
            'happier': {'key': key, 'webPort': WEB_PORT}}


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
    sy = sub.add_parser('sync-accounts', help='обновить выданные аккаунты у всех людей из мастер-конфига (запускает systemd при обновлении токена админа)')
    sy.add_argument('--master', default=os.environ.get('RA_MASTER_CONFIG', ''))
    cr = sub.add_parser('codex-refresh', help='обновлять access-токен Codex админа к сроку (служба ra-codex-refresh); --once --force — принудительно один раз')
    cr.add_argument('--master', default=os.environ.get('RA_MASTER_CONFIG', ''))
    cr.add_argument('--once', action='store_true')
    cr.add_argument('--force', action='store_true')
    au = sub.add_parser('agy-usage', help='снять остаток Gemini по админскому профилю (запускает таймер ra-agy-usage)')
    au.add_argument('--master', default=os.environ.get('RA_MASTER_CONFIG', ''))
    sh = sub.add_parser('show')
    sh.add_argument('name')
    sh.add_argument('--json', action='store_true')
    sh.add_argument('--with-secrets', action='store_true', help='только для скрипта выдачи конфига: печатает ключ Happier')
    sh.add_argument('--address', default='', help='адрес сервера (иначе server.address из --master)')
    sh.add_argument('--master', default=os.environ.get('RA_MASTER_CONFIG', ''))
    r = sub.add_parser('remove')
    r.add_argument('name')
    r.add_argument('--confirm', default='')
    args = p.parse_args(argv)
    require(os.geteuid() == 0, 'Нужен root/sudo.')
    if args.command == 'list':
        for name, status in list_users(system):
            print(name, status)
        return 0
    if args.command == 'show':
        address = args.address
        if not address and args.master:
            address = json.loads(Path(args.master).read_text(encoding='utf-8-sig')).get('server', {}).get('address', '')
        info = show(system, args.name, address, args.with_secrets)
        print(json.dumps(info, ensure_ascii=False, indent=None if args.json else 2, sort_keys=True))
        return 0
    if args.command == 'remove':
        alias = remove(system, args.name, args.confirm)
        print('удалён: %s; снимок сохранён как образ %s' % (args.name, alias))
        return 0
    if args.command == 'codex-refresh':
        require(args.master, 'Нужен --master <мастер-конфиг>.')

        def load_master():
            master, secrets = app.read_input(args.master, sys.stdin, False, diagnostic=system)
            return master, app.Engine(master, secrets, system).worker()[2]
        return codex_refresh_loop(system, load_master, args.once, args.force)
    if args.command == 'agy-usage':
        require(args.master, 'Нужен --master <мастер-конфиг>.')
        master, secrets = app.read_input(args.master, sys.stdin, False, diagnostic=system)
        return collect_agy_usage(system, master, app.Engine(master, secrets, system).worker()[2])
    if args.command == 'sync-accounts':
        require(args.master, 'Нужен --master <мастер-конфиг>.')
        import fcntl
        lockdir = system.path('/run/remoteagents-server-apply')
        lockdir.mkdir(mode=0o700, parents=True, exist_ok=True)
        lock = (lockdir / 'apply.lock').open('a')
        fcntl.flock(lock, fcntl.LOCK_EX)  # с apply и между собой: события (токен, остаток Gemini) могут прийти пачкой; одновременные выдачи затирают state
        master, secrets = app.read_input(args.master, sys.stdin, False, diagnostic=system)
        home = app.Engine(master, secrets, system).worker()[2]
        bad = 0
        for u in master.get('host', {}).get('users', []):
            if not u.get('file'):
                continue
            engine = Engine(load(u['file']), system, master.get('agentAccounts', []), home, secrets, master.get('host', {}), str(Path(args.master).resolve()))
            if engine.box() is not None:
                engine.part('accounts', lambda: engine.accounts_part(True))
            for row in engine.rows:
                print('%-8s %s: %s' % (row['state'], row['part'], row['summary']))
                bad += row['state'] not in ('ready', 'change')
        return 1 if bad else 0
    require(args.master, 'Нужен --master <мастер-конфиг> (или RA_MASTER_CONFIG): оттуда выданные аккаунты и ресурсы.')
    master, secrets = app.read_input(args.master, sys.stdin, args.secrets_stdin, diagnostic=system)
    cfg = load(args.file)
    home = app.Engine(master, secrets, system).worker()[2]
    host = master.get('host', {})
    engine = Engine(cfg, system, master.get('agentAccounts', []), home, secrets, host, str(Path(args.master).resolve()))
    rows = engine.run(args.command == 'add')
    for row in rows:
        print('%-8s %s: %s' % (row['state'], row['part'], row['summary']))
    return 0 if all(r['state'] == 'ready' for r in rows) else 1


if __name__ == '__main__':
    sys.exit(main())
