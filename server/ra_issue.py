#!/usr/bin/env python3
"""`ra-issue [<сервер>] <имя>` — выдача человека одной командой: контейнер, его аккаунт Happier и готовый конфиг ПК (v3).

Серверы равнозначны (docs/CONSTITUTION.md §4б): каждый выдаёт своим людям сам; `ra-issue <сервер> <имя>` = ssh на сервер из реестра
`servers` мастер-конфига + локальный `ra-issue <имя>` там; конфиг возвращается в stdout, промежуточных файлов нет.
Мастер-конфиг: `servers` [{name,address,sshPort,user,hostKey}] и `issue` {adminKey:{secret}, paths, self, usersDir}.
Права: только root/админ; ключ админа лежит только в секретах мастер-конфига (в контейнерах людей его нет)."""
import argparse
import importlib.util
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
NAME = re.compile(r'[a-z][a-z0-9-]{0,30}\Z')
SERVER_NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,62}\Z')
PC_NAME = re.compile(r'[A-Za-z0-9._-]{1,64}\Z')
SECRET_REF = re.compile(r'[a-z0-9][a-z0-9._-]{0,63}\Z')
HOST_KEY = re.compile(r'ssh-ed25519 [A-Za-z0-9+/]{40,200}={0,3}\Z')
ADDRESS = re.compile(r'[A-Za-z0-9][A-Za-z0-9.:-]{0,252}\Z')
LOGIN = re.compile(r'[a-z_][a-z0-9_-]{0,31}\Z')
PATH_KEYS = ('entries', 'relays', 'hops', 'cdn', 'wsEntries')
REMOTE = '/usr/local/lib/remoteagents/server/ra-issue.sh'
MASTERS = ('/root/master-config.json', '/etc/remoteagents/server-apply/master.json')
SSH_LOCAL_PORT = 22222  # порт на ПК: проброс до sshd контейнера (VS Code Remote-SSH)


class Error(Exception):
    pass


def require(ok, message):
    if not ok:
        raise Error(message)


_MODULES = {}


def module(name):
    if name in _MODULES:
        return _MODULES[name]
    spec = importlib.util.spec_from_file_location(name, HERE / (name + '.py'))
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    _MODULES[name] = m
    return m


def secretbox():
    for p in (HERE / 'secretbox.py', HERE.parent / 'lab/ralab/secretbox.py'):
        if p.is_file():
            spec = importlib.util.spec_from_file_location('ra_secretbox', p)
            m = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(m)
            return m
    raise Error('Нет secretbox.py (шифрование конфига ПК): обновите код сервера.')


# ---------- мастер-конфиг ----------
def validate_master(cfg):
    """servers/issue мастер-конфига. Секреты — только ссылками {secret}."""
    servers = cfg.get('servers', [])
    require(isinstance(servers, list) and len(servers) <= 64, 'servers: список серверов.')
    seen = set()
    for s in servers:
        require(isinstance(s, dict) and set(s) <= {'name', 'address', 'sshPort', 'user', 'hostKey'}
                and {'name', 'address', 'hostKey'} <= set(s), 'servers[]: name, address, hostKey, sshPort, user.')
        require(SERVER_NAME.fullmatch(str(s['name'])) and ADDRESS.fullmatch(str(s['address'])), 'servers[]: неверное имя или адрес.')
        require(HOST_KEY.fullmatch(str(s['hostKey'])), 'servers[%s].hostKey: «ssh-ed25519 AAAA…».' % s['name'])
        require(type(s.get('sshPort', 22)) is int and 1 <= s.get('sshPort', 22) <= 65535, 'servers[].sshPort: 1..65535.')
        require(LOGIN.fullmatch(str(s.get('user', 'root'))), 'servers[].user: логин.')
        require(s['name'] not in seen, 'servers: имя «%s» повторяется.' % s['name'])
        seen.add(s['name'])
    issue = cfg.get('issue', {})
    require(isinstance(issue, dict) and set(issue) <= {'adminKey', 'paths', 'self', 'usersDir', 'entries'}, 'issue: adminKey, paths, self, usersDir, entries.')
    entries_of(cfg)
    if 'adminKey' in issue:
        k = issue['adminKey']
        require(isinstance(k, dict) and set(k) == {'secret'} and SECRET_REF.fullmatch(str(k['secret'])), 'issue.adminKey: {"secret": "<имя>"}.')
    require('self' not in issue or issue['self'] in seen, 'issue.self: имя из servers.')
    require('usersDir' not in issue or isinstance(issue['usersDir'], str) and issue['usersDir'].startswith('/'), 'issue.usersDir: абсолютный путь.')
    paths = issue.get('paths', {})
    require(isinstance(paths, dict) and set(paths) <= {*PATH_KEYS, 'channel'}, 'issue.paths: entries, relays, hops, cdn, wsEntries, channel.')
    for k in PATH_KEYS:
        require(k not in paths or isinstance(paths[k], list) and all(isinstance(x, (dict, str)) for x in paths[k]), 'issue.paths.%s: список.' % k)
    ch = paths.get('channel')
    require(ch is None or isinstance(ch, dict) and set(ch) == {'secret'} and SECRET_REF.fullmatch(str(ch['secret'])),
            'issue.paths.channel: {"secret": "<имя>"} (sing-box outbounds ЭТОГО сервера).')


def find_master(arg):
    for p in ([arg] if arg else []) + ([os.environ['RA_MASTER_CONFIG']] if os.environ.get('RA_MASTER_CONFIG') and not arg else []) + list(MASTERS):
        if p and Path(p).is_file():
            return p
    raise Error('Нет мастер-конфига: укажите --master <файл> (или RA_MASTER_CONFIG).')


def self_name(master):
    """Это сервер из реестра: issue.self, иначе запись с адресом server.address."""
    issue = master.get('issue', {})
    if issue.get('self'):
        return issue['self']
    addr = (master.get('server') or {}).get('address')
    for s in master.get('servers', []):
        if addr and s['address'] == addr:
            return s['name']
    return None


# ---------- локальная выдача ----------
def keygen(comment):
    with tempfile.TemporaryDirectory(prefix='ra-issue-') as d:
        os.chmod(d, 0o700)
        r = subprocess.run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-C', comment, '-f', d + '/k'], capture_output=True, text=True, timeout=30)
        require(r.returncode == 0, 'ssh-keygen не сработал.')
        return Path(d + '/k').read_text(), Path(d + '/k.pub').read_text().strip()


def write_private(path, text):
    path = Path(path)
    tmp = path.with_name(path.name + '.tmp%d' % os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, 'w') as f:
        f.write(text)
    os.replace(tmp, path)


def user_file(master, name, ru):
    for u in master.get('host', {}).get('users', []):
        if u.get('name') == name and u.get('file'):
            return Path(u['file'])
    return Path(master.get('issue', {}).get('usersDir') or '/root') / ('user-%s.json' % name)


def prepare_user(path, name, pub, revoke_old, ru):
    """user-<имя>.json: нет файла — создаётся из шаблона (ресурсы — по умолчанию мастер-конфига); есть — добавляется ключ ПК."""
    created = not path.exists()
    cfg = ru.load(path) if not created else {'kind': ru.KIND, 'schema': 1, 'name': name, 'happier': {'server': 'cloud'}}
    require(cfg['name'] == name, 'В %s другое имя пользователя (%s).' % (path, cfg['name']))
    keys = [] if revoke_old else [k.strip() for k in cfg.get('ssh', {}).get('keys', [])]
    keys.append(pub)
    require(len(keys) <= 16, 'У пользователя уже 16 ключей ПК: повторите с --revoke-old (старые будут отозваны).')
    cfg.setdefault('ssh', {})['keys'] = keys
    ru.validate(cfg)
    write_private(path, json.dumps(cfg, ensure_ascii=False, indent=2) + '\n')
    return created, cfg


def revoke_in_container(system, name, keys, ru):
    text = '\n'.join(keys) + '\n'
    system.run(['incus', 'exec', name, '--', 'sh', '-c',
                'umask 077; mkdir -p %s/.ssh && cat > %s/.ssh/authorized_keys && chown -R user:user %s/.ssh' % ((ru.HOME,) * 3)],
               input=text, check=True, change=True)


def container_folders(system, name, ru, warn=None):
    """ID папок Диска контейнера из config.xml его Syncthing (команды списка в server-disk.sh нет). Ошибка — [] и предупреждение."""
    warn = warn or (lambda m: print(m, file=sys.stderr))
    try:
        r = system.run(['incus', 'exec', name, '--', 'sh', '-c', 'cat %s/.local/share/remote-disk/config.xml' % ru.HOME], check=False)
    except Exception as e:  # выдачу не роняем, причину показываем
        warn('ra-issue: список папок Диска контейнера «%s» не получен: %s' % (name, e))
        return []
    if r.returncode != 0:
        warn('ra-issue: список папок Диска контейнера «%s» не получен (код %s): %s' % (name, r.returncode, (r.stderr or '').strip()[-200:]))
        return []
    xml = re.sub(r'<defaults>.*?</defaults>', '', r.stdout or '', flags=re.S)  # шаблон новых папок, не папки
    ids = list(dict.fromkeys(i for i in re.findall(r'<folder\s[^>]*?\bid="([^"]*)"', xml) if i))
    ok = [i for i in ids if re.fullmatch(r'[A-Za-z0-9._-]{1,100}', i) and i not in ('.', '..')]
    if len(ok) != len(ids):
        warn('ra-issue: часть ID папок Диска контейнера «%s» пропущена (недопустимые символы)' % name)
    return ok[:256]


SINGBOX = '/etc/sing-box/config.json'
CHECK_BIN = '/usr/local/bin/remoteagents'
ENTRY_KINDS = ('vless', 'ws')


def entries_of(master):
    """issue.entries: [{inbound: тег входа sing-box, kind: vless|ws, name?, host?, flow?, reality?:{publicKey}}]."""
    out = []
    for e in (master.get('issue') or {}).get('entries', []) or []:
        require(isinstance(e, dict) and e.get('kind') in ENTRY_KINDS and isinstance(e.get('inbound'), str) and e['inbound'],
                'issue.entries: нужны объекты {inbound, kind: vless|ws}.')
        require(re.fullmatch(r'[A-Za-z0-9_-]{1,32}', e.get('name') or 'x'), 'issue.entries[].name: буквы, цифры, _ и -.')
        out.append(e)
    return out


def apply_singbox(system, live, reg):
    """Приводит живой sing-box к реестру: check кандидата, запись, reload; сбой — возврат прежнего. -> (новый конфиг, менялся ли)."""
    pe = module('people_entries')
    new = pe.sync_config(json.loads(json.dumps(live)), reg)
    if new == live:
        return new, False
    cand = '/etc/remoteagents/sing-box.candidate.json'
    mode = system.path(SINGBOX).stat().st_mode & 0o777
    system.write(cand, pe.dump(new), 0o600)
    try:
        system.run(['sing-box', 'check', '-c', cand], timeout=30)
    finally:
        system.path(cand).unlink(missing_ok=True)
    old_text = system.path(SINGBOX).read_bytes()
    stamp = time.strftime('%Y%m%d-%H%M%S')
    backup, n = '%s.ra-issue-%s' % (SINGBOX, stamp), 1
    while system.path(backup).exists():  # две правки в одну секунду не затирают копию
        n += 1
        backup = '%s.ra-issue-%s-%d' % (SINGBOX, stamp, n)
    system.write(backup, old_text, 0o600)
    rollback = 'cp -p %s %s && systemctl reload-or-restart sing-box' % (backup, SINGBOX)
    system.write(SINGBOX, pe.dump(new), mode)
    r = system.run(['systemctl', 'reload-or-restart', 'sing-box'], check=False, change=True, timeout=60)
    if r.returncode != 0 or not system.active('sing-box'):
        system.write(SINGBOX, old_text, mode)
        system.run(['systemctl', 'restart', 'sing-box'], check=False, change=True, timeout=60)
        raise Error('sing-box не принял входы людей: конфиг возвращён (копия %s), службу перезапустили.' % backup)
    print('sing-box изменён. Копия прежнего: %s\nОткат: %s' % (backup, rollback), file=sys.stderr)
    return new, True


def forget_entries(system, name):
    """Убрать человека из входов сервера (после ra-user remove): UUID перестаёт работать."""
    pe = module('people_entries')
    reg = pe.load(system)
    if name not in reg['people']:
        return 'входов у «%s» не было' % name
    del reg['people'][name]
    live = system.read(SINGBOX)
    require(isinstance(live, dict), 'Нет %s.' % SINGBOX)
    apply_singbox(system, live, reg)
    system.write(pe.REG, json.dumps(reg, indent=2), 0o600)
    return 'входы «%s» убраны' % name


def dry_run_entries(system, master, name, revoke_old):
    """Сводка того, что сделал бы ensure_entries. Ничего не пишет: ни sing-box, ни реестр, ни контейнер, ни ключи."""
    entries = entries_of(master)
    if not entries:
        return 'issue.entries не заданы: входы sing-box не затрагиваются.'
    pe = module('people_entries')
    live = system.read(SINGBOX)
    require(isinstance(live, dict), 'Нет %s.' % SINGBOX)
    tags = {i.get('tag') for i in live.get('inbounds', [])}
    for e in entries:
        require(e['inbound'] in tags, 'В sing-box нет входа «%s» (issue.entries).' % e['inbound'])
    reg = pe.load(system)
    reg['inbounds'] = sorted({e['inbound'] for e in entries})
    reg['host'] = str((master.get('server') or {}).get('address') or '').strip()
    person = reg['people'].get(name)
    port = (person or {}).get('port')
    if port is None:
        st = system.read('%s/%s/state.json' % (module('ra_user').STATE_DIR, name), {}) or {}
        port = (st.get('ssh') or {}).get('port')
    known = port is not None
    if person is None or revoke_old:
        person = {'uuid': 'dry-run'}
    person['port'] = port if known else 0
    reg['people'][name] = person
    new = pe.sync_config(json.loads(json.dumps(live)), reg)
    def users(cfg):
        return {(i['tag'], u.get('name')) for i in cfg.get('inbounds', []) if i.get('tag') in reg['inbounds'] for u in i.get('users', [])}
    added, removed = sorted(users(new) - users(live)), sorted(users(live) - users(new))
    ro = [json.dumps(r, sort_keys=True) for r in live.get('route', {}).get('rules', [])]
    rn = [json.dumps(r, sort_keys=True) for r in new.get('route', {}).get('rules', [])]
    if new == live and known and not revoke_old:
        return 'DRY-RUN: без изменений (правила и пользователь %s%s уже есть; sing-box не трогался бы).' % (pe.PREFIX, name)
    lines = ['DRY-RUN (ничего не записано, sing-box не перезапускался):',
             '  пользователь %s%s: добавится во входы %s' % (pe.PREFIX, name, ', '.join(sorted({t for t, _ in added})) or '— (уже есть)'),
             '  порт контейнера: %s' % (port if known else 'будет назначен ra-user add (контейнера ещё нет); в правилах пока 0'),
             '  назначение: %s:%s -> 127.0.0.1:порт' % (reg['host'] or '—', port if known else '?'),
             '  правил маршрута: +%d / -%d (людей в реестре, кроме %s: %d)' % (
                 len([r for r in rn if r not in ro]), len([r for r in ro if r not in rn]), name, len([n for n in reg['people'] if n != name])),
             '  входы (теги): %s' % ', '.join(reg['inbounds'])]
    if removed:
        lines.append('  ВНИМАНИЕ, пользователи уйдут: %s' % ', '.join('%s/%s' % x for x in removed))
    if revoke_old:
        lines.append('  --revoke-old: UUID будет заменён.')
    return '\n'.join(lines)


def ensure_entries(system, master, name, port, revoke_old):
    """Свой UUID человека во входах сервера + правило «только к его контейнеру». Идемпотентно.
    -> (канал JSON-текст | None, wsEntries, строка о состоянии) либо None, если входы не заданы в мастер-конфиге."""
    import uuid as uuidlib
    entries = entries_of(master)
    if not entries:
        return None
    pe = module('people_entries')
    live = system.read(SINGBOX)
    require(isinstance(live, dict), 'Нет %s: сначала примените serverNetwork (server-apply), входы создаёт он.' % SINGBOX)
    tags = {i.get('tag') for i in live.get('inbounds', [])}
    for e in entries:
        require(e['inbound'] in tags, 'В sing-box нет входа «%s» (issue.entries): добавьте его в serverNetwork.inbounds и примените server-apply.' % e['inbound'])
    reg = pe.load(system)
    reg['inbounds'] = sorted({e['inbound'] for e in entries})
    reg['host'] = str((master.get('server') or {}).get('address') or '').strip()  # назначение канала ПК: сузить правило до <host>:<порт>
    flows = {e['inbound']: e.get('flow') for e in entries if e.get('flow')}
    person = reg['people'].get(name)
    state = 'без изменений'
    if person is None or revoke_old:
        state = 'UUID создан' if person is None else 'UUID заменён (старый отозван)'
        person = {'uuid': str(uuidlib.uuid4())}
    if flows:
        person['flow'] = sorted(set(flows.values()))[0]
    person['port'] = port
    if reg['people'].get(name) != person:
        reg['people'][name] = person
    new, changed = apply_singbox(system, live, reg)
    if changed:
        state = state if state != 'без изменений' else 'правила входов обновлены'
    system.write(pe.REG, json.dumps(reg, indent=2), 0o600)
    address = (master.get('server') or {}).get('address', '')
    try:
        channel, ws = pe.client_paths(person['uuid'], new['inbounds'], entries, address,
                                      lambda f: system.path(f).read_text())
    except (ValueError, KeyError, OSError) as exc:
        raise Error('Входы людей: ' + str(exc))
    return channel, ws, state


def person_lan(ucfg):
    """ЛВС ПК человека — только из его записи (lan.mode=server и hosts); общая ЛВС хоста людям не выдаётся."""
    lan = (ucfg or {}).get('lan') or {}
    if lan.get('mode', 'server') != 'server':
        return []
    share = {k: lan[k] for k in ('subnets', 'domains') if lan.get(k)}
    out = []
    for h in lan.get('hosts', []):
        item = {'name': h.get('name', h['host']), 'host': h['host'], 'port': h.get('port', 22)}
        if share:
            item['share'] = {'enabled': True, **share}
        out.append(item)
    return out


def build_config(master, secrets, info, priv, pc, password, generated=None, ucfg=None):
    sb = secretbox()
    issue = master.get('issue', {})
    address = info.get('address') or ''
    require(address, 'В мастер-конфиге нет server.address: сервер не знает, как до него дойти.')
    key = (info['happier']['key'] or {}).get('value')
    require(key, 'У пользователя нет ключа аккаунта Happier (ra-user add не завершился?).')
    key_name = 'happier-access-key-' + info['name']
    require(SECRET_REF.fullmatch(key_name), 'Неверное имя секрета Happier.')
    p = issue.get('paths', {})
    paths = {k: json.loads(json.dumps(p[k])) for k in PATH_KEYS if k in p}
    chan = None
    if p.get('channel'):
        chan = secrets.get(p['channel']['secret'])
        require(chan, 'issue.paths.channel ждёт секрет «%s».' % p['channel']['secret'])
    if generated:  # входы сервера: канал и WS с UUID этого человека
        g_channel, g_ws, _state = generated
        chan = g_channel or chan
        paths['wsEntries'] = list(paths.get('wsEntries', [])) + g_ws
        # Прямой SSH в конфиг не кладём как relay: relay в программе — это VLESS-узел (канал шлёт на host:port VLESS),
        # а порт контейнера — sshd; такой «relay» только сыплет мусор в sshd («banner exchange: invalid format»).
        # Прямой SSH (ssh-direct) программа добавляет сама всегда.
    elif not any(paths.get(k) for k in PATH_KEYS) and not chan:
        # Своих внешних входов у сервера в мастер-конфиге нет: единственный путь — прямой SSH в контейнер.
        paths['relays'] = [{'name': 'direct', 'host': address, 'port': info['port'], 'enabled': True}]
    exit_ips = list((master.get('egress') or {}).get('exitIps') or [])
    if not exit_ips and (master.get('proxyOut') or {}).get('exitIp'):
        exit_ips = [master['proxyOut']['exitIp']]
    lan = person_lan(ucfg)
    cfg = {'format': 'remoteagents-2', 'name': pc,
           'server': {'host': address, 'port': info['port'], 'user': info['login'], 'hostKey': info['hostKey'], 'key': priv},
           'paths': {**paths, 'secrets': {key_name: key}},
           'happier': {'key': {'secret': key_name}, 'localWeb': {'enabled': True, 'port': info['happier']['webPort'], 'serverPort': info['happier']['webPort']}},
           'control': True, 'autostart': True, 'vpn': {'mode': 'auto', 'bridges': [], 'exitIPs': exit_ips, 'direct': {'domains': []}},
           'lan': lan, 'tun': {'enabled': True},
           # Диск: каталог по умолчанию у программы своё для каждой ОС; серверный Диск в контейнере (~/Disk), порт синхронизации программа берёт по ssh-каналу.
           'disk': {'enabled': True, 'folders': list((ucfg.get('disk') or {}).get('folders', []))},
           # VS Code Remote-SSH: проброс до sshd контейнера на локальный порт ПК + запись ssh config (ключ тот же, что у канала).
           'forwards': [{'listen': SSH_LOCAL_PORT, 'to': '127.0.0.1:22'}],
           'serverSsh': {'alias': 'ra-' + info['name'], 'port': SSH_LOCAL_PORT, 'user': info['login']}}
    if chan:
        cfg['paths']['channel'] = chan
    cfg['kdf'] = sb.new_kdf()
    k = sb.derive(password, cfg['kdf'])
    cfg['check'] = sb.make_check(k)
    cfg['server']['key'] = sb.encrypt(cfg['server']['key'], k)
    if 'channel' in cfg['paths']:
        cfg['paths']['channel'] = sb.encrypt(cfg['paths']['channel'], k)
    cfg['paths']['secrets'] = {n: sb.encrypt(json.dumps(v), k) for n, v in cfg['paths']['secrets'].items()}
    return json.dumps(cfg, ensure_ascii=False, separators=(',', ':'))


def issue_local(name, master_path, system, password='', pc=None, revoke_old=False, secrets_stdin=False, euid=None, stdin=None, log=None):
    """Выдача на ЭТОМ сервере. Возвращает (текст конфига, строка-итог без секретов)."""
    import server_apply as app
    ru = module('ra_user')
    log = log or (lambda m: None)
    require((os.geteuid() if euid is None else euid) == 0, 'Выдавать конфиги может только админ (root/sudo).')
    require(NAME.fullmatch(name) is not None, 'Имя человека: a-z, 0-9, «-», до 31 символа, с буквы.')
    pc = pc or name
    require(PC_NAME.fullmatch(pc) is not None, 'Имя ПК: латиница, цифры, «._-», до 64 символов.')
    master, secrets = app.read_input(master_path, stdin or sys.stdin, secrets_stdin, diagnostic=system)
    path = user_file(master, name, ru)
    priv, pub = keygen('ra-pc:' + pc)
    created, ucfg = prepare_user(path, name, pub, revoke_old, ru)
    log('%s: %s' % (path, 'создан из шаблона' if created else 'ключ ПК добавлен'))
    home = app.Engine(master, secrets, system).worker()[2]
    engine = ru.Engine(ucfg, system, master.get('agentAccounts', []), home, secrets, master.get('host', {}))
    rows = engine.run(True)  # готовность веба ждёт сама служба (ExecStartPost), повтора нет
    bad = [r for r in rows if r['state'] != 'ready']
    require(not bad, 'ra-user add не завершён: ' + '; '.join('%s — %s' % (r['part'], r['summary']) for r in bad))
    if revoke_old:
        revoke_in_container(system, name, ucfg['ssh']['keys'], ru)
    address = (master.get('server') or {}).get('address', '')
    info = ru.show(system, name, address, True)
    generated = ensure_entries(system, master, name, info['port'], revoke_old)
    if not (ucfg.get('disk') or {}).get('folders'):
        ucfg = {**ucfg, 'disk': {**(ucfg.get('disk') or {}), 'folders': container_folders(system, name, ru)}}
    text = build_config(master, secrets, info, priv, pc, password, generated, ucfg)
    summary = 'ГОТОВО %s (ПК %s): контейнер %s:%s, %s; конфиг %d байт%s' % (
        name, pc, address, info['port'], 'создан' if created else 'повтор: тот же контейнер и аккаунт', len(text.encode()),
        '' if password else ', без пароля')
    if generated:
        summary += '; входы сервера: %s' % generated[2]
    return text, summary


# ---------- другой сервер по реестру ----------
def issue_remote(srv, name, master, secrets, password, pc, revoke_old, runner=subprocess.run):
    """ssh на сервер из реестра -> там `ra-issue <имя>`; конфиг приходит в stdout (без промежуточных файлов)."""
    key = secrets.get(master.get('issue', {}).get('adminKey', {}).get('secret', ''))
    require(key, 'Нет ключа админа: issue.adminKey ждёт секрет в мастер-конфиге этого сервера.')
    port = srv.get('sshPort', 22)
    with tempfile.TemporaryDirectory(prefix='ra-issue-ssh-') as d:  # ключ живёт только на время вызова, в каталоге 0700
        os.chmod(d, 0o700)
        write_private(d + '/id', key.rstrip('\n') + '\n')
        write_private(d + '/known', '%s %s\n' % (srv['address'] if port == 22 else '[%s]:%d' % (srv['address'], port), srv['hostKey']))
        cmd = ['ssh', '-i', d + '/id', '-o', 'IdentitiesOnly=yes', '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
               '-o', 'UserKnownHostsFile=' + d + '/known', '-o', 'GlobalKnownHostsFile=/dev/null', '-o', 'ConnectTimeout=15',
               '-p', str(port), '%s@%s' % (srv.get('user', 'root'), srv['address']), REMOTE, name, '--password-stdin', '--out', '-']
        if pc:
            cmd += ['--pc', pc]
        if revoke_old:
            cmd.append('--revoke-old')
        r = runner(cmd, input=password + '\n', capture_output=True, text=True, timeout=900)
    require(r.returncode == 0, 'Сервер «%s»: выдача не удалась (код %s): %s' % (srv['name'], r.returncode, mask((r.stderr or '').strip()[-400:], key)))
    out = (r.stdout or '').strip()
    require(out.startswith('{'), 'Сервер «%s» вернул не конфиг.' % srv['name'])
    return out, 'ГОТОВО %s на сервере %s (%s): конфиг %d байт' % (name, srv['name'], srv['address'], len(out.encode())) + ('' if password else ', без пароля')


def mask(text, *secrets):
    for s in secrets:
        if s:
            text = text.replace(s, '***')
    return text


def check_config(text, password, binary):
    """Go-парсер: `remoteagents config check --password-file F -`. Проверка обязательна: нет бинарника — стоп."""
    require(binary and os.access(binary, os.X_OK), 'Нет бинарника проверки конфига remoteagents (%s): его ставит install.sh.' % (binary or CHECK_BIN))
    with tempfile.TemporaryDirectory(prefix='ra-issue-chk-') as d:
        os.chmod(d, 0o700)
        write_private(d + '/pw', password)
        r = subprocess.run([binary, 'config', 'check', '--password-file', d + '/pw', '-'], input=text, capture_output=True, text=True, timeout=60)
    require(r.returncode == 0, 'Go-проверка конфига не прошла: ' + (r.stdout + r.stderr).strip()[-400:])
    return 'проверка Go-парсером: ' + (r.stdout.strip() or 'ok')


def main(argv=None, system=None, euid=None, runner=subprocess.run):
    p = argparse.ArgumentParser(prog='ra-issue', description='Выдача человека: контейнер + Happier + конфиг ПК. ra-issue [<сервер>] <имя>')
    p.add_argument('target', nargs='+', help='<имя> или <сервер> <имя>')
    p.add_argument('--out', help='файл конфига (0600); «-» или без флага — в stdout')
    p.add_argument('--password-stdin', action='store_true', help='пароль конфига — первой строкой stdin')
    p.add_argument('--password-file')
    p.add_argument('--pc', help='имя ПК в конфиге (по умолчанию = имя человека)')
    p.add_argument('--forget', action='store_true', help='убрать входы сервера человека (после ra-user remove); конфиг не выдаётся')
    p.add_argument('--dry-run', action='store_true', help='только сводка изменений sing-box; ничего не пишется (ни sing-box, ни ключи, ни контейнер)')
    p.add_argument('--revoke-old', action='store_true', help='отозвать прежние ключи ПК этого человека')
    p.add_argument('--master', default='', help='мастер-конфиг (иначе RA_MASTER_CONFIG, /root/master-config.json)')
    p.add_argument('--secrets-stdin', action='store_true', help='секреты мастер-конфига со stdin (как у ra-user)')
    p.add_argument('--check-bin', default=os.environ.get('RA_REMOTEAGENTS_BIN', CHECK_BIN), help='бинарник remoteagents для Go-проверки')
    args = p.parse_args(argv)
    if args.forget:
        require(len(args.target) == 1 and NAME.fullmatch(args.target[0]), '--forget: ra-issue <имя> --forget.')
        require((os.geteuid() if euid is None else euid) == 0, 'Выдавать конфиги может только админ (root/sudo).')
        import server_apply as app0
        print(forget_entries(system or app0.System(), args.target[0]))
        return 0
    require(len(args.target) <= 2, 'Нужно: ra-issue <имя> или ra-issue <сервер> <имя>.')
    require(not (args.password_stdin and args.secrets_stdin), '--password-stdin и --secrets-stdin вместе нельзя.')
    require((os.geteuid() if euid is None else euid) == 0, 'Выдавать конфиги может только админ (root/sudo).')
    password = os.environ.get('RA_PASSWORD', '')
    if args.password_file:
        password = Path(args.password_file).read_text().rstrip('\r\n')
    stdin = sys.stdin
    if args.password_stdin:
        password = stdin.readline().rstrip('\r\n')
    import server_apply as app
    system = system or app.System()
    master_path = find_master(args.master)
    name = args.target[-1]
    server = args.target[0] if len(args.target) == 2 else None
    local = server is None
    master = secrets = None
    if not local:
        master, secrets = app.read_input(master_path, stdin, args.secrets_stdin, diagnostic=system)
        reg = {s['name']: s for s in master.get('servers', [])}
        require(server in reg, 'Сервера «%s» нет в реестре servers мастер-конфига (есть: %s).' % (server, ', '.join(sorted(reg)) or 'пусто'))
        local = server == self_name(master)
    require(NAME.fullmatch(name) is not None, 'Имя человека: a-z, 0-9, «-», до 31 символа, с буквы.')
    if args.dry_run:
        require(local, '--dry-run: только для этого сервера (запускайте на самом сервере).')
        if master is None:
            master, _ = app.read_input(master_path, stdin, args.secrets_stdin, diagnostic=system)
        print(dry_run_entries(system, master, name, args.revoke_old))
        return 0
    note = None
    if local:
        text, summary = issue_local(name, master_path, system, password, args.pc, args.revoke_old, args.secrets_stdin if master is None else False,
                                    euid, stdin)
    else:
        text, summary = issue_remote(reg[server], name, master, secrets, password, args.pc, args.revoke_old, runner)
    note = check_config(text, password, args.check_bin)
    out = args.out
    if out and out != '-':
        write_private(out, text)
        print(summary + '; файл ' + out + (' (' + note + ')' if note else ''))
    else:
        sys.stdout.write(text + '\n')
        print(summary + (' (' + note + ')' if note else ''), file=sys.stderr)
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except Exception as exc:  # наши Error, ra_user.Error и server_apply.Error — понятное сообщение без трейса
        if type(exc).__name__ != 'Error':
            raise
        print('Стоп: %s' % exc, file=sys.stderr)
        sys.exit(1)
