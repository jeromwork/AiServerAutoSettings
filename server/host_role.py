"""Роль `host` для server-apply: Incus + принудительный выход контейнеров только через sing-box/proxyOut.

Конфиг: kind "remoteagents-host", schema 1 (server/host-config.schema.json). Старый режим
(remoteagents-config) этим модулем не затрагивается. Всё идёт через System из server_apply
(пути, команды, секреты не печатаются), так что тесты подставляют каталог и runner.

Модель защиты (fail-closed): трафик из incusbr0 попадает ТОЛЬКО в tun sing-box (policy routing
iif incusbr0 -> таблица 20000 с blackhole по умолчанию); nftables (inet ra_host, приоритет -10)
пропускает из моста только в ra-htun и в канал моста Лаборатории, остальное, включая IPv6, DROP.
NAT моста выключен: даже при ошибке пакет с адресом контейнера в интернет не уйдёт.
sing-box работает отдельной службой ra-host-singbox (не трогает sing-box.service и SSH хоста).
"""
import hashlib
import importlib.util
import ipaddress
import json
from pathlib import Path
import re
import time

SOURCE = Path(__file__).resolve().parent
ETC = '/etc/remoteagents/host'
LIB = '/usr/local/lib/remoteagents/host'
STATE_FILE = '/var/lib/remoteagents/host-role/state.json'
BRIDGE = 'incusbr0'
TUN = 'ra-htun'
TABLE = 20000
NAME = re.compile(r'[a-z][a-z0-9-]{0,30}\Z')
LIMIT = re.compile(r'[0-9]+(?:\.[0-9]+)?(?:[KMGT]i?B|[KMGT]B|B)?\Z')
SECRET_REF = re.compile(r'[A-Za-z0-9._-]{1,64}\Z')
PACKAGES = ('incus', 'nftables', 'iproute2', 'curl', 'ca-certificates', 'jq')
UNITS = {
    'ra-host-net.service': (
        '[Unit]\nDescription=RemoteAgents host: правила выхода контейнеров (nftables, policy routing)\n'
        'Before=incus.service ra-host-singbox.service\nAfter=network-pre.target\nWants=network-pre.target\n\n'
        '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=' + LIB + '/ra-host-net.sh base\n\n'
        '[Install]\nWantedBy=multi-user.target\n'),
    'ra-host-singbox.service': (
        '[Unit]\nDescription=RemoteAgents host: sing-box выхода контейнеров\n'
        'After=ra-host-net.service network-online.target\nRequires=ra-host-net.service\nWants=ra-host-routes.service\n\n'
        '[Service]\nExecStartPre=/usr/bin/sing-box check -c ' + ETC + '/sing-box.json\n'
        'ExecStart=/usr/bin/sing-box run -c ' + ETC + '/sing-box.json\nRestart=always\nRestartSec=3\n'
        'LimitNOFILE=1048576\nAmbientCapabilities=CAP_NET_ADMIN CAP_NET_BIND_SERVICE\n\n'
        '[Install]\nWantedBy=multi-user.target\n'),
    # Событие, не таймер: маршрут ставится, когда systemd увидит устройство ra-htun.
    'ra-host-routes.service': (
        '[Unit]\nDescription=RemoteAgents host: маршрут таблицы контейнеров в tun\n'
        'BindsTo=sys-subsystem-net-devices-ra\\x2dhtun.device\nAfter=sys-subsystem-net-devices-ra\\x2dhtun.device\n'
        'PartOf=ra-host-singbox.service\n\n'
        '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=' + LIB + '/ra-host-net.sh tun\n'),
}


SHARED_UNIT = (
    '[Unit]\nDescription=RemoteAgents host: правила выхода контейнеров (nftables, policy routing; общий TUN базовой сети)\n'
    'Before=incus.service\nAfter=network-pre.target\nWants=network-pre.target\n\n'
    '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=' + LIB + '/ra-host-net.sh base\n\n'
    '[Install]\nWantedBy=multi-user.target\n')


class Error(Exception):
    pass


class Missing(Error):
    def __init__(self, name):
        self.name = name


def require(ok, message):
    if not ok:
        raise Error(message)


def _proxy_out():
    spec = importlib.util.spec_from_file_location('proxy_out', SOURCE / 'proxy_out.py')
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def _ip(value, what):
    try:
        return ipaddress.ip_address(value)
    except (ValueError, TypeError):
        raise Error(what + ': нужен IP-адрес.') from None


def _only(value, allowed, where):
    require(isinstance(value, dict), where + ': нужен объект.')
    require(set(value) <= set(allowed), where + ': неизвестное поле.')


def _proxy(value, where, base=False):
    _only(value, ('type', 'server', 'port', 'login', 'password', 'exitIp', 'checkUrl'), where)
    po = _proxy_out()
    try:
        po.endpoint(value.get('type'), value.get('server'), value.get('port'))
        po.credentials(value.get('login', ''), 'x' if value.get('password') else '')
    except Exception as exc:
        raise Error(where + ': ' + str(exc)) from None
    _ip(value.get('exitIp'), where + '.exitIp')
    require(not ipaddress.ip_address(value['exitIp']).is_loopback, where + '.exitIp: не loopback.')
    if 'password' in value:
        require(isinstance(value['password'], dict) and set(value['password']) <= {'secret', 'hint'} and
                SECRET_REF.fullmatch(str(value['password'].get('secret', ''))), where + '.password: нужен {"secret": "имя"}.')
    url = value.get('checkUrl')
    require(base and isinstance(url, str) and url.startswith('https://') and len(url) <= 2048 and '\n' not in url
            or not base and url is None, where + '.checkUrl: обязателен в общем proxyOut (https://…), у пользователя не задаётся.')


HOST_KEYS = ('incus', 'limits', 'proxyOut', 'bridge', 'users')
PROXY_KEYS = ('type', 'server', 'port', 'login', 'password', 'exitIp', 'checkUrl')


def from_master(section, master_proxy=None):
    """Раздел `host` мастер-конфига -> конфиг роли (формат host.json без kind). proxyOut по умолчанию общий мастера."""
    require(isinstance(section, dict), 'host: нужен объект.')
    _only(section, HOST_KEYS, 'host')
    config = json.loads(json.dumps(section))
    if 'proxyOut' not in config and master_proxy:
        config['proxyOut'] = {k: v for k, v in master_proxy.items() if k in PROXY_KEYS}
    config.update(kind='remoteagents-host', schema=1)
    return validate(config)


def validate(config):
    require(isinstance(config, dict) and config.get('kind') == 'remoteagents-host' and
            type(config.get('schema')) is int and config['schema'] == 1, 'Нужен конфиг remoteagents-host, schema=1.')
    _only(config, ('kind', 'schema', 'hint', 'incus', 'limits', 'proxyOut', 'bridge', 'users', 'secrets'), 'host.json')
    incus = config.get('incus', {})
    _only(incus, ('subnet', 'dns'), 'incus')
    net = ipaddress.ip_network(incus.get('subnet', '10.200.0.0/24'), strict=True)
    require(net.version == 4 and net.prefixlen <= 29 and net.is_private, 'incus.subnet: нужна приватная IPv4-сеть до /29.')
    for dns in incus.get('dns', []):
        require(_ip(dns, 'incus.dns').version == 4 and ipaddress.ip_address(dns).is_global, 'incus.dns: публичные IPv4.')
    limits = config.get('limits', {})
    _only(limits, ('cpu', 'memory', 'disk'), 'limits')
    require(type(limits.get('cpu', 2)) is int and 1 <= limits.get('cpu', 2) <= 256, 'limits.cpu: 1..256.')
    for key in ('memory', 'disk'):
        require(LIMIT.fullmatch(str(limits.get(key, '1GiB'))) is not None, 'limits.' + key + ': например 2GiB.')
    require('proxyOut' in config, 'Нужен раздел proxyOut: без выхода контейнеры не получают интернет.')
    _proxy(config['proxyOut'], 'proxyOut', base=True)
    bridge = config.get('bridge')
    if bridge is not None:
        _only(bridge, ('address', 'port'), 'bridge')
        _ip(bridge.get('address'), 'bridge.address')
        require(ipaddress.ip_address(bridge['address']).version == 4, 'bridge.address: IPv4.')
        require(type(bridge.get('port')) is int and 1 <= bridge['port'] <= 65535, 'bridge.port вне диапазона.')
    seen, ips = set(), set()
    for user in config.get('users', []):
        _only(user, ('name', 'ip', 'proxyOut', 'cpu', 'memory', 'disk', 'file'), 'users[]')
        require('file' not in user or isinstance(user['file'], str) and user['file'].startswith('/'), 'users[].file: абсолютный путь к user-<имя>.json.')
        require(NAME.fullmatch(str(user.get('name', ''))) is not None, 'users[].name: a-z, 0-9, «-», до 31 символа.')
        require(user['name'] not in seen, 'Имена users повторяются.')
        seen.add(user['name'])
        ip = _ip(user.get('ip'), 'users[].ip')
        require(ip in net and ip not in (net.network_address, net.broadcast_address, net[1]), 'users[].ip: вне подсети моста или занят шлюзом.')
        require(str(ip) not in ips, 'users[].ip повторяются.')
        ips.add(str(ip))
        if 'proxyOut' in user:
            _proxy(user['proxyOut'], 'users[].proxyOut')
    return config


def _sha(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True).encode()).hexdigest()


class Engine:
    def __init__(self, config, secrets=None, system=None, ssh_checked=False, public_only=False, shared=False, tun=None):
        self.config = json.loads(json.dumps(config))
        # shared: в мастер-конфиге есть serverNetwork/egress — контейнеры выходят через общий TUN базовой сети, своего sing-box нет.
        self.shared, self.tun = bool(shared), tun or (TUN if not shared else 'ra-tun')
        self.secrets = dict(secrets or {})
        self.s = system
        self.rows = []
        self.command = 'plan'
        self.subnet = ipaddress.ip_network(self.config.get('incus', {}).get('subnet', '10.200.0.0/24'))
        self.gateway = str(self.subnet[1])

    # ---------- общее ----------
    def row(self, part, state, message, **fields):
        self.rows.append(dict(part=part, state=state, summary=message, **fields))
        return state == 'ready'

    def secret(self, ref, standard):
        name = (ref or {}).get('secret', standard)
        value = self.secrets.get(name)
        if not value:
            raise Missing(name)
        return value

    def creds(self, proxy, standard):
        if not proxy.get('login'):
            return '', ''  # авторизация по IP: без логина и пароля
        return proxy['login'], self.secret(proxy.get('password'), standard) if proxy.get('password') else ''

    def proxies(self):
        """[(tag, proxy dict, (login, password), source_ip|None)] — общий первым."""
        base = self.config['proxyOut']
        result = [('proxy-out', base, self.creds(base, 'proxy-out-password'), None)]
        for user in self.config.get('users', []):
            if 'proxyOut' in user:
                own = {**user['proxyOut'], 'checkUrl': base['checkUrl']}
                result.append(('user-' + user['name'], own, self.creds(own, 'proxy-out-password-' + user['name']), user['ip']))
        return result

    # ---------- генерация файлов ----------
    def singbox_config(self):
        po = _proxy_out()
        outbounds, rules, dns_rules, dns_servers, inbounds = [], [], [], [], []
        port = 17890
        for tag, proxy, (login, password), ip in self.proxies():
            item = po.outbound(proxy['type'], proxy['server'], proxy['port'], login, password)
            item['tag'] = tag
            outbounds.append(item)
            dns_tag = 'dns-' + tag
            dns_servers.append({'type': 'tcp', 'tag': dns_tag, 'server': (self.config.get('incus', {}).get('dns') or ['1.1.1.1'])[0], 'detour': tag})
            if ip:
                rules.append({'source_ip_cidr': [ip + '/32'], 'outbound': tag})
                dns_rules.append({'source_ip_cidr': [ip + '/32'], 'server': dns_tag})
            # Локальный вход только для проверки выхода (loopback, без доступа из контейнеров).
            inbounds.append({'type': 'mixed', 'tag': 'probe-' + tag, 'listen': '127.0.0.1', 'listen_port': port})
            rules.insert(0, {'inbound': ['probe-' + tag], 'outbound': tag})
            port += 1
        inbounds.insert(0, {'type': 'tun', 'tag': 'ra-tun-in', 'interface_name': TUN, 'address': ['172.19.200.1/30'],
                            'auto_route': False, 'stack': 'system'})
        return {
            'log': {'level': 'warn'},
            'dns': {'servers': dns_servers, 'rules': dns_rules, 'final': 'dns-proxy-out', 'strategy': 'ipv4_only'},
            'inbounds': inbounds,
            'outbounds': outbounds,  # direct-выхода нет вообще
            'route': {'auto_detect_interface': True, 'rules': [{'action': 'sniff'}, {'protocol': 'dns', 'action': 'hijack-dns'},
                                {'ip_is_private': True, 'action': 'reject'}, *rules],
                      'final': 'proxy-out', 'default_domain_resolver': 'dns-proxy-out'},
        }

    def probes(self):
        port = 17890
        out = []
        for tag, proxy, auth, _ip_ in self.proxies():
            out.append((tag, 'socks5h://127.0.0.1:' + str(port), proxy['exitIp']))
            port += 1
        return out

    def nft(self):
        bridge = self.config.get('bridge')
        lines = ['table inet ra_host', 'delete table inet ra_host', 'table inet ra_host {', '  chain forward {',
                 '    type filter hook forward priority -10; policy accept;',
                 '    iifname "%s" meta nfproto ipv6 drop' % BRIDGE,
                 '    oifname "%s" meta nfproto ipv6 drop' % BRIDGE,
                 '    iifname "%s" oifname "%s" accept' % (BRIDGE, self.tun)]
        if bridge:
            lines.append('    iifname "%s" ip daddr %s tcp dport %d accept' % (BRIDGE, bridge['address'], bridge['port']))
        lines += ['    iifname "%s" accept' % self.tun,
                  '    oifname "%s" ct state established,related accept' % BRIDGE,
                  '    iifname "%s" drop' % BRIDGE,
                  '    oifname "%s" drop' % BRIDGE, '  }', '  chain input {',
                  '    type filter hook input priority -10; policy accept;',
                  '    iifname "%s" meta nfproto ipv6 drop' % BRIDGE,
                  '    iifname "%s" ct state established,related accept' % BRIDGE,
                  '    iifname "%s" udp sport 68 udp dport 67 accept' % BRIDGE]
        if self.shared:  # DNS контейнеров: dnsmasq моста (наружу его запросы идут через разрешённый egress.resolvers)
            lines += ['    iifname "%s" ip daddr %s udp dport 53 accept' % (BRIDGE, self.gateway),
                      '    iifname "%s" ip daddr %s tcp dport 53 accept' % (BRIDGE, self.gateway)]
        if bridge and bridge['address'] == self.gateway:
            lines.append('    iifname "%s" tcp dport %d accept' % (BRIDGE, bridge['port']))
        lines += ['    iifname "%s" drop' % BRIDGE, '  }', '  chain output {',
                  '    type filter hook output priority -10; policy accept;',
                  '    oifname "%s" meta nfproto ipv6 drop' % BRIDGE, '  }', '}']
        return '\n'.join(lines) + '\n'

    def script(self):
        if self.shared:
            return ('#!/bin/bash\n# Генерируется server-apply (роль host, общий TUN). Не редактировать.\nset -eu\nexport PATH=/usr/sbin:/usr/bin:/sbin:/bin\n'
                    'case "${1:-}" in\nbase)\n  sysctl -qw net.ipv4.ip_forward=1\n  nft -f %s/nft.conf\n'
                    '  ip -4 rule del priority 110 2>/dev/null || true\n  ip -4 route flush table %d 2>/dev/null || true\n'  # хвосты старого режима со своим sing-box
                    '  ip -6 rule del priority 110 2>/dev/null || true\n  ip -6 rule add priority 110 iif %s prohibit ;;\n'
                    '*) echo "usage: $0 base" >&2; exit 2 ;;\nesac\n') % (ETC, TABLE, BRIDGE)
        bridge = self.config.get('bridge')
        keep = ''
        if bridge and bridge['address'] != self.gateway:
            keep = 'ip -4 rule del priority 100 2>/dev/null || true\nip -4 rule add priority 100 iif %s to %s/32 lookup main\n' % (BRIDGE, bridge['address'])
        return ('#!/bin/bash\n# Генерируется server-apply (роль host). Не редактировать.\nset -eu\nexport PATH=/usr/sbin:/usr/bin:/sbin:/bin\n'
                'case "${1:-}" in\nbase)\n  sysctl -qw net.ipv4.ip_forward=1\n  nft -f %s/nft.conf\n%s'
                '  ip -4 rule del priority 110 2>/dev/null || true\n  ip -4 rule add priority 110 iif %s lookup %d\n'
                '  ip -6 rule del priority 110 2>/dev/null || true\n  ip -6 rule add priority 110 iif %s prohibit\n'
                '  ip -4 route replace blackhole default table %d metric 4000 ;;\n'
                'tun)\n  sysctl -qw net.ipv4.conf.%s.rp_filter=0\n  ip -4 route replace default dev %s table %d metric 100 ;;\n'
                '*) echo "usage: $0 base|tun" >&2; exit 2 ;;\nesac\n') % (ETC, ''.join('  ' + l + '\n' for l in keep.splitlines()),
                                                                          BRIDGE, TABLE, BRIDGE, TABLE, TUN, TUN, TABLE)

    def files(self):
        data = {
            ETC + '/nft.conf': (self.nft(), 0o644),
            LIB + '/ra-host-net.sh': (self.script(), 0o755),
        }
        if self.shared:
            data['/etc/systemd/system/ra-host-net.service'] = (SHARED_UNIT, 0o644)
            return data
        data[ETC + '/sing-box.json'] = (json.dumps(self.singbox_config(), indent=1, sort_keys=True) + '\n', 0o600)
        for name, text in UNITS.items():
            data['/etc/systemd/system/' + name] = (text, 0o644)
        return data

    def incus_desired(self):
        limits = self.config.get('limits', {})
        net = {'ipv4.address': self.gateway + '/' + str(self.subnet.prefixlen), 'ipv4.nat': 'false', 'ipv4.dhcp': 'true',
               'ipv6.address': 'none', 'dns.mode': 'none',
               'raw.dnsmasq': 'dhcp-option=6,' + ','.join(self.config.get('incus', {}).get('dns') or ['1.1.1.1', '8.8.8.8'])}
        if self.shared:  # UDP-DNS наружу через HTTP-прокси невозможен: контейнеры спрашивают dnsmasq моста (шлюз)
            net = {k: v for k, v in net.items() if k != 'raw.dnsmasq'}
            net['dns.mode'] = 'managed'
        profile = {'description': 'RemoteAgents user container (no host mounts, no idmap)',
                   'config': {'limits.cpu': str(limits.get('cpu', 2)), 'limits.memory': limits.get('memory', '2GiB'),
                              'security.nesting': 'true', 'security.privileged': 'false'},
                   'devices': {'eth0': {'name': 'eth0', 'network': BRIDGE, 'type': 'nic',
                                       'security.port_isolation': 'true'},
                               'root': {'path': '/', 'pool': 'default', 'size': limits.get('disk', '20GiB'), 'type': 'disk'},
                               'tun': {'path': '/dev/net/tun', 'source': '/dev/net/tun', 'type': 'unix-char'}}}
        return net, profile

    # ---------- проверки ----------
    def same(self, path, text, mode):
        p = self.s.path(path)
        return p.exists() and p.read_text() == text and p.stat().st_mode & 0o777 == mode

    def installed(self, package):
        return self.s.run(['dpkg-query', '-W', '-f=${Status}', package], check=False).stdout.strip() == 'install ok installed'

    def ip_via(self, proxy_url, url, auth=None):
        po = _proxy_out()
        args = ['curl', '--disable', '--fail', '--silent', '--max-time', '15', '-K', '-', url]
        got = self.s.run(args, input=po.curl_config(proxy_url, auth), check=False)
        return got.stdout.strip() if got.returncode == 0 else None

    def direct_check(self):
        """Прокси должен работать и давать exitIp ДО любых изменений (логин/пароль — через stdin curl)."""
        po = _proxy_out()
        url = self.config['proxyOut']['checkUrl']
        # С системным TUN (базовая сеть) прямой curl к серверу прокси уходит в TUN и в тот же прокси (он отвечает 403 сам себе):
        # для общего прокси мастера проверяем обычным запросом — он и так идёт через proxy-out.
        tun = self.s.run(['ip', 'link', 'show', 'ra-tun'], check=False).returncode == 0
        for tag, proxy, auth, _ in self.proxies():
            if tun and proxy['server'] == (self.config.get('proxyOut') or {}).get('server') and tag == 'proxy-out':
                plain = self.s.run(['curl', '--disable', '--fail', '--silent', '--max-time', '15', url], check=False)
                got = plain.stdout.strip() if plain.returncode == 0 else None
            else:
                got = self.ip_via(po.proxy_url(proxy['type'], proxy['server'], proxy['port']), url, auth if auth[0] else None)
            require(got == proxy['exitIp'], 'Прокси «' + tag + '» не отвечает или выходит не с exitIp; ничего не изменено.')

    def chain_check(self):
        if self.shared:
            if self.s.run(['nft', 'list', 'table', 'inet', 'ra_host'], check=False).returncode:
                return False, 'нет правил nftables ra_host'
            if self.s.run(['sysctl', '-n', 'net.ipv4.ip_forward'], check=False).stdout.strip() != '1':
                return False, 'ip_forward выключен'
            return True, 'контейнеры выходят через общий TUN %s (замок egress закрывает остальное)' % self.tun
        url = self.config['proxyOut']['checkUrl']
        for tag, local, expected in self.probes():
            if self.ip_via(local, url) != expected:
                return False, 'выход «' + tag + '» через sing-box не совпадает с exitIp'
        if self.s.run(['nft', 'list', 'table', 'inet', 'ra_host'], check=False).returncode:
            return False, 'нет правил nftables ra_host'
        rules = self.s.run(['ip', '-4', 'rule', 'show'], check=False).stdout
        if 'iif ' + BRIDGE + ' lookup ' + str(TABLE) not in rules:
            return False, 'нет policy routing контейнеров'
        return True, 'выход проверен: ' + ', '.join(t for t, _, _ in self.probes())

    # ---------- части ----------
    def packages(self, apply):
        missing = [p for p in PACKAGES if not self.installed(p)]
        singbox = self.shared or self.s.run(['sing-box', 'version'], check=False).returncode == 0
        if not missing and singbox:
            return self.row('packages', 'ready', 'пакеты на месте')
        if not apply:
            return self.row('packages', 'change', 'будут установлены: ' + ', '.join(missing + ([] if singbox else ['sing-box'])))
        s = self.s
        s.run(['apt-get', 'update'], change=True, timeout=300)
        if missing:
            s.run(['apt-get', 'install', '-y', '--no-install-recommends', *missing], change=True, timeout=600)
        if not singbox:
            with s.private_file('') as key:
                s.run(['curl', '--disable', '--noproxy', '*', '--fail', '--silent', '--location', '--max-redirs', '3', '--max-time', '60',
                       '-o', key, 'https://sing-box.app/gpg.key'])
                require(key.read_bytes().startswith(b'-----BEGIN PGP PUBLIC KEY BLOCK-----'), 'Репозиторий sing-box не вернул открытый ключ.')
                s.write('/etc/apt/keyrings/sagernet.asc', key.read_bytes(), 0o644)
            s.write('/etc/apt/sources.list.d/sagernet.list',
                    'deb [signed-by=/etc/apt/keyrings/sagernet.asc] https://deb.sagernet.org/ * *\n', 0o644)
            s.run(['apt-get', 'update'], change=True, timeout=300)
            s.run(['apt-get', 'install', '-y', 'sing-box'], change=True, timeout=300)
            # Пакетная служба sing-box нам не нужна: у роли своя (ra-host-singbox).
            s.run(['systemctl', 'disable', '--now', 'sing-box.service'], check=False, change=True)
        return self.row('packages', 'ready', 'пакеты установлены')

    def incus(self, apply):
        net, profile = self.incus_desired()
        state = self.s.read(STATE_FILE, {})
        digest = _sha([net, profile])
        have_net = self.s.run(['incus', 'network', 'show', BRIDGE], check=False).returncode == 0
        have_profile = self.s.run(['incus', 'profile', 'show', 'ra-user'], check=False).returncode == 0
        self.check_conflict(state, have_net)
        if have_net and have_profile and state.get('incus') == digest:
            return self.row('incus', 'ready', 'мост %s и профиль ra-user на месте' % BRIDGE)
        ours = bool(state.get('incus'))
        foreign = (have_net or have_profile) and not ours
        s = self.s
        diffs = []
        if foreign and have_net:
            diffs = [k for k, v in net.items() if s.run(['incus', 'network', 'get', BRIDGE, k], check=False).stdout.strip() != v]
            require(s.run(['incus', 'network', 'get', BRIDGE, 'ipv4.nat'], check=False).stdout.strip() != 'true',
                    'Конфликт: у существующего моста %s включён NAT — это обходит принудительный выход контейнеров. Ничего не изменено.' % BRIDGE)
        if foreign and have_net and have_profile:
            note = 'мост %s и профиль ra-user уже были — не меняю' % BRIDGE
            return self.row('incus', 'ready', note + ('; отличия моста: ' + ', '.join(diffs) if diffs else ''))
        if not apply:
            return self.row('incus', 'change', ('будут созданы только отсутствующие части (чужое/уже было — не меняю): ' if foreign else 'будут настроены ')
                            + 'мост %s (без NAT), хранилище dir и профиль ra-user' % BRIDGE)
        have_pool = s.run(['incus', 'storage', 'show', 'default'], check=False).returncode == 0
        if not have_net or not have_pool:
            preseed = {'storage_pools': [] if have_pool else [{'name': 'default', 'driver': 'dir'}],
                       'networks': [] if have_net else [{'name': BRIDGE, 'type': 'bridge', 'config': net}],
                       'profiles': [] if have_pool and foreign else [{'name': 'default', 'devices': {
                           'root': {'path': '/', 'pool': 'default', 'type': 'disk'},
                           'eth0': {'name': 'eth0', 'network': BRIDGE, 'type': 'nic',
                                       'security.port_isolation': 'true'}}}]}
            s.run(['incus', 'admin', 'init', '--preseed'], input=json.dumps(preseed), change=True, timeout=300)
        if not foreign or not have_net:
            for key, value in net.items():
                if s.run(['incus', 'network', 'get', BRIDGE, key], check=False).stdout.strip() != value:
                    s.run(['incus', 'network', 'set', BRIDGE, key, value], change=True)
        if not have_profile:
            s.run(['incus', 'profile', 'create', 'ra-user'], change=True)
            s.run(['incus', 'profile', 'edit', 'ra-user'], input=json.dumps(profile), change=True)
        elif ours:
            s.run(['incus', 'profile', 'edit', 'ra-user'], input=json.dumps(profile), change=True)
        if not foreign:
            s.write(STATE_FILE, json.dumps({**state, 'incus': digest}, sort_keys=True) + '\n')
        return self.row('incus', 'ready', 'мост %s и профиль ra-user настроены' % BRIDGE + ('; существовавшее не менялось' if foreign else ''))

    def check_conflict(self, state, have_net=None):
        """Чужой мост incusbr0 с другим адресом — стоп: не переписываем сеть, в которой уже живут чужие контейнеры."""
        if have_net is None:
            have_net = self.s.run(['incus', 'network', 'show', BRIDGE], check=False).returncode == 0
        if not have_net or state.get('incus'):
            return
        require(self.s.run(['incus', 'network', 'get', BRIDGE, 'ipv4.nat'], check=False).stdout.strip() != 'true',
                'Конфликт: у существующего моста %s включён NAT — это обходит принудительный выход контейнеров. Ничего не изменено.' % BRIDGE)
        want = self.incus_desired()[0]['ipv4.address']
        have = self.s.run(['incus', 'network', 'get', BRIDGE, 'ipv4.address'], check=False).stdout.strip()
        require(have in ('', want), 'Конфликт: мост %s уже существует с адресом %s, а в конфиге %s. Ничего не изменено; '
                'выровняйте subnet в разделе incus под существующий мост (или переименуйте его) и повторите.' % (BRIDGE, have, want))

    def containers(self):
        """Только чтение: описанные в users[] сверяем, остальные не трогаем (строка в плане). Ничего не создаём и не пересоздаём."""
        out = self.s.run(['incus', 'list', '--format', 'json'], check=False)
        try:
            found = {c['name']: c for c in json.loads(out.stdout or '[]')} if out.returncode == 0 else {}
        except (ValueError, KeyError, TypeError):
            found = {}
        wanted = {u['name']: u for u in self.config.get('users', [])}
        notes, diff = [], []
        for name, user in wanted.items():
            box = found.get(name)
            if box is None:
                notes.append('нет контейнера «%s» (создаётся отдельным шагом, здесь не создаётся)' % name)
                continue
            addrs = [a.get('address') for net in ((box.get('state') or {}).get('network') or {}).values()
                     for a in net.get('addresses', []) if a.get('family') == 'inet']
            fixed = (box.get('expanded_devices') or {}).get('eth0', {}).get('ipv4.address')
            if addrs and user['ip'] not in addrs or not addrs and fixed and fixed != user['ip']:
                diff.append('«%s»: в конфиге %s, у контейнера %s (не меняется)' % (name, user['ip'], ', '.join(addrs) or fixed))
        foreign = sorted(set(found) - set(wanted))
        text = 'контейнеры Incus: описано %d, найдено %d' % (len(wanted), len(found))
        if foreign:
            text += '; не описаны в конфиге и не тронуты: ' + ', '.join(foreign)
        if diff:
            text += '; отличия: ' + '; '.join(diff)
        if notes:
            text += '; ' + '; '.join(notes)
        return self.row('containers', 'ready', text)

    def egress(self, apply):
        files = self.files()
        changed = [p for p, (text, mode) in files.items() if not self.same(p, text, mode)]
        units = ('ra-host-net.service',) if self.shared else ('ra-host-net.service', 'ra-host-singbox.service')
        running = all(self.s.active(u) for u in units)
        if not changed and running:
            ok, reason = self.chain_check()
            return self.row('egress', 'ready' if ok else 'blocked', reason if ok else reason + '; нужен apply')
        if not apply:
            return self.row('egress', 'change', ('будут записаны nftables и ra-host-net (выход контейнеров через общий TUN)' if self.shared else
                                                 'будут записаны sing-box, nftables, маршрутизация и службы ra-host-*') + '; автооткат при неверном выходе')
        if not self.shared:
            self.direct_check()
        s = self.s
        before = {p: (s.path(p).read_bytes() if s.path(p).exists() else None) for p in files}
        was_running = running
        try:
            for path, (text, mode) in files.items():
                s.write(path, text, mode)
            if not self.shared:
                s.run(['sing-box', 'check', '-c', s.path(ETC + '/sing-box.json')])
            s.run(['systemctl', 'daemon-reload'], change=True)
            s.run(['systemctl', 'enable', *units], change=True)
            s.run(['systemctl', 'restart', 'ra-host-net.service'], change=True)   # nft первым: fail-closed
            if not self.shared:
                s.run(['systemctl', 'restart', 'ra-host-singbox.service'], change=True)
            ok, reason = self.chain_check()
            require(ok, reason)
        except Exception as exc:
            self.rollback(before, was_running)
            reason = str(exc) if isinstance(exc, Error) else 'проверка выхода не прошла (%s)' % type(exc).__name__
            return self.row('egress', 'blocked', 'откат: ' + reason)
        return self.row('egress', 'ready', reason)

    def rollback(self, before, was_running):
        s = self.s
        for path, data in before.items():
            p = s.path(path)
            if data is None:
                p.unlink(missing_ok=True)
            else:
                s.write(path, data, 0o600 if path.endswith('sing-box.json') else 0o755 if path.endswith('.sh') else 0o644)
        s.run(['systemctl', 'daemon-reload'], check=False, change=True)
        if was_running:
            s.run(['systemctl', 'restart', 'ra-host-net.service', 'ra-host-singbox.service'], check=False, change=True)
        else:
            # Первый запуск: sing-box останавливаем, а nft-защита остаётся (интернета у контейнеров нет, сервер не светится).
            s.run(['systemctl', 'stop', 'ra-host-singbox.service', 'ra-host-routes.service'], check=False, change=True)

    # ---------- команды ----------
    def part(self, name, fn):
        try:
            return fn()
        except Missing as exc:
            return self.row(name, 'waiting', 'ждёт секрет «' + exc.name + '»', missing=[exc.name])
        except Error as exc:
            return self.row(name, 'error', str(exc))
        except Exception:
            return self.row(name, 'error', 'не выполнено; диагностический вывод скрыт.')

    def run(self, command, prefix=''):
        self.command = command
        apply = command == 'apply'
        try:
            self.check_conflict(self.s.read(STATE_FILE, {}))
        except Error as exc:
            self.row('incus', 'error', str(exc))
            return self.result(command)
        ok = self.part('packages', lambda: self.packages(apply))
        if apply and not ok:
            self.row('incus', 'blocked', 'не настраивается: пакеты не установлены')
            self.row('egress', 'blocked', 'не настраивается: пакеты не установлены')
        else:
            # Выход (и защита nft) раньше Incus: мост никогда не поднимается без правил.
            self.part('egress', lambda: self.egress(apply))
            if apply and self.rows[-1]['state'] != 'ready':
                self.row('incus', 'blocked', 'не настраивается: выход не подтверждён')
            else:
                self.part('incus', lambda: self.incus(apply))
                if self.s.run(['incus', 'version'], check=False).returncode == 0:
                    self.part('containers', self.containers)
        if prefix:
            for r in self.rows:
                r['part'] = prefix + r['part']
        return self.result(command)

    def result(self, command):
        return {'schema': 1, 'code': 'host-role', 'command': command, 'parts': self.rows, 'actions': list(self.s.actions),
                'ok': all(r['state'] == 'ready' for r in self.rows), 'degraded': [], 'checkedAt': int(time.time())}
