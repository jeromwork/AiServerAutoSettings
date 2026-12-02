"""Входы сервера для людей: у каждого человека свой UUID, ведущий ТОЛЬКО к ssh-порту его контейнера (docs/CONSTITUTION.md §4б).

Реестр /etc/remoteagents/people-entries.json (0600): {"inbounds": [теги входов sing-box], "people": {имя: {"uuid", "port"}}}.
Пользователь входа называется «p-<имя>»; правило маршрута `auth_user` подменяет назначение на 127.0.0.1:<порт контейнера>,
поэтому, что бы клиент ни запросил, он попадёт только к своему контейнеру. Модуль без побочных эффектов: чистые функции над
JSON sing-box; запись и перезагрузку делает вызывающий (ra_issue; server-apply через base_network подмешивает тот же реестр)."""
import copy
import ipaddress
import json

REG = '/etc/remoteagents/people-entries.json'
PREFIX = 'p-'


def load(system):
    reg = system.read(REG, {}) or {}
    reg.setdefault('inbounds', [])
    reg.setdefault('people', {})
    return reg


def _mine(user):
    return str(user.get('name', '')).startswith(PREFIX)


def merge_users(inbounds, reg):
    """Подмешивает пользователей-людей во входы из реестра; чужих пользователей входа не трогает."""
    out = copy.deepcopy(inbounds)
    for inb in out:
        if inb.get('tag') in reg['inbounds']:
            users = [u for u in inb.get('users', []) if not _mine(u)]
            for name, p in sorted(reg['people'].items()):
                u = {'name': PREFIX + name, 'uuid': p['uuid']}
                if p.get('flow'):
                    u['flow'] = p['flow']
                users.append(u)
            inb['users'] = users
    return out


def _is_ip(host):
    try:
        ipaddress.ip_address(host)
        return True
    except ValueError:
        return False


def _dest(host):
    """Условие «назначение = сам сервер» для правила маршрута: IP -> ip_cidr /32, имя -> domain."""
    return {'ip_cidr': [host + ('/128' if ':' in host else '/32')]} if _is_ip(host) else {'domain': [host]}


def rules(reg):
    """Правила маршрута людей (идут в начале route.rules, раньше общего ip_is_private и final).
    Есть reg['host'] (адрес сервера из server.address — ровно то, что канал ПК шлёт как назначение): к sshd контейнера уходит
    только <host>:<порт контейнера>; затем reject для частных адресов и самого сервера (остальные порты, loopback, другие
    контейнеры); всё прочее — в штатный выход (final). Без host (старый реестр) — прежнее правило «весь трафик в sshd»,
    пока ra-issue не перевыдаст вход и не запишет host.
    Только TCP: выход сервера — http-прокси, UDP/QUIC через него не идёт; такой UDP не маскируется, а падает в логе proxy-out."""
    if not reg['inbounds']:
        return []
    host = str(reg.get('host') or '').strip()
    people = sorted(reg['people'].items())
    out = []
    for n, p in people:
        base = {'inbound': list(reg['inbounds']), 'auth_user': [PREFIX + n]}
        route = {'action': 'route', 'outbound': 'direct-out', 'override_address': '127.0.0.1', 'override_port': p['port']}
        out.append({**base, **(dict(_dest(host), port=[p['port']]) if host else {}), **route})
    if host and people:
        users = [PREFIX + n for n, _ in people]
        out.append({'inbound': list(reg['inbounds']), 'auth_user': users, 'ip_is_private': True, 'action': 'reject'})
        out.append({'inbound': list(reg['inbounds']), 'auth_user': users, **_dest(host), 'action': 'reject'})
    return out


def sync_config(data, reg):
    """Приводит конфиг sing-box к реестру: пользователи входов и правила в начале route.rules. Идемпотентно."""
    data['inbounds'] = merge_users(data.get('inbounds', []), reg)
    route = data.setdefault('route', {})
    old = route.get('rules', [])
    route['rules'] = rules(reg) + [r for r in old if not any(str(a).startswith(PREFIX) for a in r.get('auth_user', []))]
    return data


def client_outbound(inbound, uuid, address, entry, read_text):
    """Клиентская сторона входа (формат Go: outbounds[type=vless] канала). Сертификат/ключи Reality берутся из входа сервера."""
    tls_in = inbound.get('tls') or {}
    o = {'type': 'vless', 'server': address, 'server_port': inbound['listen_port'], 'uuid': uuid}
    if entry.get('flow'):
        o['flow'] = entry['flow']
    if tls_in.get('enabled'):
        tls = {'enabled': True, 'server_name': entry.get('host') or tls_in.get('server_name') or address}
        reality = tls_in.get('reality') or {}
        if reality.get('enabled'):
            pub = (entry.get('reality') or {}).get('publicKey')
            if not pub:
                raise ValueError('вход «%s» с Reality: нужен issue.entries[].reality.publicKey' % inbound['tag'])
            ids = reality.get('short_id') or ['']
            tls['server_name'] = entry.get('host') or (reality.get('handshake') or {}).get('server') or tls['server_name']
            tls['reality'] = {'enabled': True, 'public_key': pub, 'short_id': ids[0] if isinstance(ids, list) else ids}
            tls['utls'] = {'enabled': True, 'fingerprint': 'chrome'}
        else:
            cert = tls_in.get('certificate')
            if isinstance(cert, list):
                cert = '\n'.join(cert)
            if not cert and tls_in.get('certificate_path'):
                cert = read_text(tls_in['certificate_path'])
            if cert:
                tls['certificate'] = cert  # самоподписанный: клиент доверяет только ему
        o['tls'] = tls
    return o


def client_paths(reg_person_uuid, cfg_inbounds, entries, address, read_text):
    """-> (channel JSON-текст | None, [wsEntries])."""
    by_tag = {i.get('tag'): i for i in cfg_inbounds}
    channel, ws = None, []
    for e in entries:
        inb = by_tag[e['inbound']]
        o = client_outbound(inb, reg_person_uuid, address, e, read_text)
        tr = inb.get('transport') or {}
        if e['kind'] == 'ws':
            if tr.get('type') != 'ws':
                raise ValueError('вход «%s»: kind ws требует transport ws' % inb['tag'])
            tls = o.get('tls') or {}
            item = {'name': e.get('name') or 'ws', 'host': tls.get('server_name', address), 'address': address,
                    'port': inb['listen_port'], 'path': tr.get('path', '/')}
            if tls.get('certificate'):
                item['certificate'] = tls['certificate']
            ws.append(item)
            if channel is None:  # без VLESS-входа канал строится на том же WS (клиент берёт из него uuid)
                o['transport'] = {'type': 'ws', 'path': tr.get('path', '/'), 'headers': {'Host': item['host']}}
                channel = {'outbounds': [o]}
        else:
            channel = {'outbounds': [o]}
    return (json.dumps(channel, separators=(',', ':')) if channel else None), ws


def dump(data):
    """Единый вид файла sing-box (как пишет base_network): иначе сверка восстановления гоняла бы службу по кругу."""
    return json.dumps(data) + '\n'


def render(text, reg):
    """Снимок конфига для восстановления + люди из реестра. Нет людей — текст не меняется ни на байт."""
    if not reg['inbounds'] and not reg['people']:
        return text
    return dump(sync_config(json.loads(text), reg))
