"""Замок выхода сервера: наружу только через свой sing-box (и его exitIps), иначе drop.

Ключ мастер-конфига `egress` (server/egress-lock.schema.json). Без ключа поведение сервера не меняется.
Модуль генерирует: nft-таблицу `inet ra_egress`, правку правил sing-box (порты 22/3389/37091 и публичные
direct-CIDR больше не идут мимо прокси), сторожа (systemd drop-in + файл состояния /run/ra-egress/state)
и скрипт отката. Всё применяется через System движка server_apply (пути/команды подменяются в тестах).

Модель: sing-box жив -> интернет через прокси; sing-box не работает -> интернета нет (fail-closed).
Никакого переключения на другие прокси. Таймеров-опросов нет: сторож — события systemd.
OpenVPN клиники и tun-lan-* замком не затрагиваются (задаются через egress.allow / интерфейс tun-lan-*).
"""
import ipaddress
import json
import re

TABLE = 'ra_egress'
ETC = '/etc/remoteagents/egress'
LIB = '/usr/local/lib/remoteagents/egress'
STATE_DIR = '/var/lib/remoteagents/egress-lock'
PENDING = STATE_DIR + '/pending'
RUN_STATE = '/run/ra-egress/state'
SINGBOX = '/etc/sing-box/config.json'
SINGBOX_UNIT = 'sing-box.service'
ROLLBACK_UNIT = 'ra-egress-rollback'
NETWORKD_KEEP = '/etc/systemd/networkd.conf.d/10-remoteagents-keep-foreign.conf'
NETWORKD_HEAL = '/etc/systemd/system/systemd-networkd.service.d/10-remoteagents-heal.conf'
NEEDRESTART = '/etc/needrestart/conf.d/50-remoteagents-networkd.conf'
ROLLBACK_SECONDS = 120
PORTS = frozenset({22, 3389, 37091})
DEFAULT_BRIDGES = ('docker0', 'br-*', 'incusbr0', 'virbr0')
PRIVATE4 = ('10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '169.254.0.0/16', '127.0.0.0/8', '224.0.0.0/4')
IFACE = re.compile(r'[A-Za-z0-9_.:-]{1,14}\*?\Z')
USER = re.compile(r'[a-z_][a-z0-9_-]{0,31}\Z')
MODES = ('proxy-only', 'observe')
KEYS = ('mode', 'exitIps', 'proxyServerIps', 'dns', 'resolvers', 'tunInterface', 'bridges', 'directCidrs', 'allow', 'singBoxUser', 'hint')


class Error(Exception):
    pass


ALLOWED_DIRECT = '77.91.72.183/32'


def require(ok, message):
    if not ok:
        raise Error(message)


def _ip4(value, what):
    try:
        ip = ipaddress.ip_address(value)
    except (ValueError, TypeError):
        raise Error(what + ': нужен IPv4-адрес.') from None
    require(ip.version == 4 and not (ip.is_loopback or ip.is_unspecified or ip.is_multicast or ip.is_link_local),
            what + ': нужен обычный IPv4-адрес.')
    return str(ip)


def _net4(value, what):
    try:
        net = ipaddress.ip_network(value, strict=True)
    except (ValueError, TypeError):
        raise Error(what + ': нужна IPv4-сеть CIDR.') from None
    require(net.version == 4, what + ': нужна IPv4-сеть CIDR.')
    return net


def _iface(value, what):
    require(isinstance(value, str) and IFACE.fullmatch(value) is not None, what + ': имя интерфейса (до 15 символов, «*» только в конце).')
    return value


def _list(value, what, limit=64):
    require(isinstance(value, list) and len(value) <= limit, what + ': нужен список.')
    return value


def validate(egress, proxy=None):
    """Проверка ключа `egress`; `proxy` — раздел proxyOut (нужен адрес сервера прокси)."""
    require(isinstance(egress, dict) and set(egress) <= set(KEYS), 'egress: неизвестное поле.')
    require(egress.get('mode') in MODES, 'egress.mode: proxy-only или observe.')
    ips = _list(egress.get('exitIps'), 'egress.exitIps')
    require(ips, 'egress.exitIps: нужен хотя бы один IP выхода.')
    for ip in ips:
        _ip4(ip, 'egress.exitIps')
    require(len(set(ips)) == len(ips), 'egress.exitIps: повторы.')
    for ip in _list(egress.get('proxyServerIps', []), 'egress.proxyServerIps'):
        _ip4(ip, 'egress.proxyServerIps')
    for ip in _list(egress.get('resolvers', []), 'egress.resolvers'):
        _ip4(ip, 'egress.resolvers')
    for ip in _list(egress.get('dns', []), 'egress.dns'):
        _ip4(ip, 'egress.dns')
    if proxy is not None:
        require(isinstance(proxy, dict) and proxy, 'egress требует раздел proxyOut.')
        try:
            ipaddress.ip_address(proxy.get('server'))
            literal = True
        except (ValueError, TypeError):
            literal = False
        # sing-box подключается к серверу прокси: нужен его IP; имя без egress.dns не разрешится.
        require(literal or egress.get('proxyServerIps'), 'egress.proxyServerIps: proxyOut.server задан именем, укажите его IP-адреса.')
        require(literal or egress.get('dns'), 'egress.dns: proxyOut.server задан именем, укажите DNS для sing-box.')
        if proxy.get('exitIp'):
            require(proxy['exitIp'] in ips, 'egress.exitIps должен включать proxyOut.exitIp.')
    _iface(egress.get('tunInterface', 'tun0'), 'egress.tunInterface')
    for name in _list(egress.get('bridges', []), 'egress.bridges'):
        _iface(name, 'egress.bridges')
    # Жёсткое правило владельца: прямой выход мимо замка — только к проду S Parfum, ничего другого и никогда.
    direct = _list(egress.get('directCidrs', []), 'egress.directCidrs')
    require(all(n == ALLOWED_DIRECT for n in direct) and len(direct) <= 1,
            'egress.directCidrs: допустимо только ["%s"] (прод S Parfum), любое другое значение отвергается.' % ALLOWED_DIRECT)
    if egress.get('singBoxUser') is not None:
        require(isinstance(egress['singBoxUser'], str) and USER.fullmatch(egress['singBoxUser']) is not None, 'egress.singBoxUser: имя пользователя.')
    for item in _list(egress.get('allow', []), 'egress.allow', 16):
        require(isinstance(item, dict) and set(item) <= {'ip', 'proto', 'port', 'user', 'hint'}, 'egress.allow[]: неизвестное поле.')
        _ip4(item.get('ip'), 'egress.allow[].ip')
        require(item.get('proto') in ('tcp', 'udp'), 'egress.allow[].proto: tcp или udp.')
        require(type(item.get('port')) is int and 1 <= item['port'] <= 65535, 'egress.allow[].port: 1..65535.')
        if item.get('user') is not None:
            require(isinstance(item['user'], str) and USER.fullmatch(item['user']) is not None, 'egress.allow[].user: имя пользователя.')
    return egress


# ---------- nftables ----------
def _set(values):
    return '{ ' + ', '.join(values) + ' }'


def nft(egress, drop_prefix='ra-egress-drop '):
    """Текст таблицы inet ra_egress. observe: те же правила, но вместо drop — только log+counter."""
    require(set(egress.get('directCidrs') or []) <= {ALLOWED_DIRECT}, 'egress.directCidrs: допустимо только ' + ALLOWED_DIRECT)
    enforce = egress['mode'] == 'proxy-only'
    tun = egress.get('tunInterface', 'tun0')
    bridges = list(egress.get('bridges') or DEFAULT_BRIDGES)
    user = egress.get('singBoxUser')
    sb = 'meta skuid "%s"' % user if user else 'socket cgroupv2 level 2 "system.slice/%s"' % SINGBOX_UNIT
    exits = sorted(set(egress['exitIps']) | set(egress.get('proxyServerIps', [])))
    last = ['limit rate 10/minute burst 5 packets log prefix "%s"' % drop_prefix, 'counter drop' if enforce else 'counter']

    out = ['    oifname "lo" accept',
           # Только ответы: исходящие соединения, начатые до замка, исключения не получают.
           '    ct direction reply ct state established,related accept',
           '    oifname "%s" accept' % tun, '    oifname "tun-lan-*" accept']
    out += ['    oifname "%s" accept' % b for b in bridges]
    out += ['    ip daddr %s accept' % _set(PRIVATE4), '    ip daddr 255.255.255.255 accept',
            '    meta l4proto ipv6-icmp icmpv6 type { nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept',
            '    ip6 daddr fe80::/10 accept',
            '    %s ip daddr %s accept' % (sb, _set(exits))]
    if egress.get('dns'):
        out += ['    %s ip daddr %s %s dport 53 accept' % (sb, _set(egress['dns']), proto) for proto in ('udp', 'tcp')]
    if egress.get('resolvers'):  # системный резолвер (systemd-resolved привязан к eth0 и идёт мимо TUN): DNS-запросы любому процессу
        out += ['    ip daddr %s %s dport 53 accept' % (_set(egress['resolvers']), proto) for proto in ('udp', 'tcp')]
    for item in egress.get('allow', []):
        who = 'meta skuid "%s" ' % item['user'] if item.get('user') else ''
        out.append('    %sip daddr %s %s dport %d accept' % (who, item['ip'], item['proto'], item['port']))
    if egress.get('directCidrs'):
        out.append('    ip daddr %s accept' % _set(egress['directCidrs']))
    out += ['    ' + line for line in last]

    fwd = ['    oifname "lo" accept', '    oifname "%s" accept' % tun, '    oifname "tun-lan-*" accept']
    fwd += ['    oifname "%s" accept' % b for b in bridges]
    fwd.append('    ct direction reply ct state established,related accept')
    for b in bridges:
        fwd.append('    iifname "%s" ip daddr %s accept' % (b, _set(PRIVATE4)))
    for b in bridges:
        fwd += ['    iifname "%s" %s' % (b, line) for line in last]
    lines = ['table inet ' + TABLE, 'delete table inet ' + TABLE, 'table inet ' + TABLE + ' {',
             '  chain output {', '    type filter hook output priority -10; policy accept;', *out, '  }',
             '  chain forward {', '    type filter hook forward priority -10; policy accept;', *fwd, '  }', '}']
    return '\n'.join(lines) + '\n'


# ---------- sing-box ----------
def _values(rule, key):
    value = rule[key]
    return value if isinstance(value, list) else [value]


def patch_singbox(config, egress):
    """(кандидат, изменения). Остальное в конфиге не меняется; direct-правило без ограничения назначения — отказ."""
    result = json.loads(json.dumps(config))
    route = result.get('route', {})
    require(route.get('final') == 'proxy-out', 'sing-box: ожидается route.final=proxy-out.')
    direct = {o.get('tag') for o in result.get('outbounds', []) if o.get('type') == 'direct'}
    require(set(egress.get('directCidrs') or []) <= {ALLOWED_DIRECT}, 'egress.directCidrs: допустимо только ' + ALLOWED_DIRECT)
    keep = [_net4(n, 'egress.directCidrs') for n in egress.get('directCidrs', [])]
    rules, changes = [], {'ports': [], 'cidrs': [], 'removed': 0}
    for original in route.get('rules', []):
        rule = dict(original)
        if rule.get('outbound') not in direct:
            rules.append(rule)
            continue
        if str(rule.get('override_address', '')).startswith('127.') and 'override_port' in rule:
            # Вход ПК (p-<имя>): ip_cidr/domain/port здесь СУЖАЮТ правило до <адрес сервера>:<порт контейнера>; снимать их нельзя.
            rules.append(rule)
            continue
        require(rule.get('type') != 'logical' and not rule.get('invert'), 'sing-box: логическое/инвертированное direct-правило требует ручной проверки.')
        require(not ('port' in rule and 'source_port' in rule), 'sing-box: правило с port и source_port вместе требует ручной проверки.')
        require(not [k for k in ('domain', 'domain_suffix', 'domain_keyword', 'domain_regex', 'geoip', 'geosite', 'rule_set') if k in rule],
                'sing-box: direct-правило по домену/геобазе требует ручной проверки.')
        # Ограничивает назначение только: частные сети и source_port (ответы нашего sshd/каналов ПК).
        bounded = 'source_port' in rule or 'source_port_range' in rule or rule.get('ip_is_private') is True
        # Вход ПК (p-<имя>, ra-issue): назначение жёстко подменено на loopback самого сервера (sshd контейнера) — наружу не ведёт.
        bounded = bounded or str(rule.get('override_address', '')).startswith('127.')
        if 'port' in rule:
            ports = _values(rule, 'port')
            require(all(type(p) is int for p in ports), 'sing-box: неподдерживаемый формат port.')
            changes['ports'] += sorted(set(ports) & PORTS)
            # Исходящие порты больше не обход: остаток port не ограничивает назначение.
            del rule['port']
        if 'ip_cidr' in rule:
            kept = []
            for raw in _values(rule, 'ip_cidr'):
                net = _net4(raw, 'sing-box ip_cidr') if ':' not in raw else None
                if net is None or any(net.subnet_of(ipaddress.ip_network(p)) for p in PRIVATE4) or any(net.subnet_of(k) for k in keep):
                    kept.append(raw)
                else:
                    changes['cidrs'].append(raw)
            del rule['ip_cidr']
            if kept:
                rule['ip_cidr'] = kept
                bounded = True
        if not bounded:
            require('port' in original or 'ip_cidr' in original, 'sing-box: direct-правило без ограничения назначения требует ручной проверки.')
            changes['removed'] += 1
            continue
        rules.append(rule)
    if keep:
        require('direct-out' in direct, 'sing-box: нет outbound direct-out для egress.directCidrs.')
        own = {'ip_cidr': [ALLOWED_DIRECT], 'outbound': 'direct-out'}
        if own not in rules:
            at = next((i + 1 for i, r in enumerate(rules) if r.get('action') == 'hijack-dns'), None)
            if at is None:
                at = next((i for i, r in enumerate(rules) if r.get('ip_is_private') is True), len(rules))
            rules.insert(at, own)
    result.setdefault('route', {})['rules'] = rules
    changes['ports'] = sorted(set(changes['ports']))
    return result, changes


def describe(changes):
    parts = []
    if changes['ports']:
        parts.append('порты %s пойдут через proxy-out' % ','.join(map(str, changes['ports'])))
    if changes['cidrs']:
        parts.append('публичных direct-CIDR убрано: %d' % len(changes['cidrs']))
    if changes['removed']:
        parts.append('правил direct убрано: %d' % changes['removed'])
    return '; '.join(parts) or 'правила sing-box уже без обходов'


# ---------- сторож и откат ----------
def units(egress):
    mode = egress['mode']
    lock = ('[Unit]\nDescription=RemoteAgents: замок выхода сервера (nftables %s, режим %s)\n'
            'After=nftables.service network-pre.target\nBefore=%s\nWants=network-pre.target\n\n'
            '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/usr/sbin/nft -f %s/nft.conf\n'
            'ExecStartPost=-%s/ra-egress.sh state lock\n\n[Install]\nWantedBy=multi-user.target\n') % (TABLE, mode, SINGBOX_UNIT, ETC, LIB)
    # События systemd вместо опроса: падение sing-box -> запись в журнал и в файл состояния; перезапуск — штатный.
    dropin = ('[Unit]\nStartLimitIntervalSec=0\n\n[Service]\nRestart=always\nRestartSec=3\n'
              'ExecStartPost=-+%s/ra-egress.sh state up\nExecStopPost=-+%s/ra-egress.sh state down\n') % (LIB, LIB)
    # networkd (перезапуск из needrestart после unattended-upgrade) стирал чужие ip rule sing-box/VPN клиники -> выход мимо прокси (03.12.2026).
    keep = ('# RemoteAgents: networkd не удаляет чужие ip rule/маршруты (sing-box, VPN клиники) при перезапуске (03.12.2026)\n'
            '[Network]\nManageForeignRoutingPolicyRules=no\nManageForeignRoutes=no\n')
    # На systemd 255.4 ManageForeign* НЕ защищает: networkd при старте всё равно сносит правила 9000-9010 (проверено на VPS 03.12).
    # Поэтому: (а) needrestart не трогает networkd, (б) после любого (пере)запуска networkd — событием ExecStartPost — правила чинит heal.
    heal = ('# RemoteAgents: после (пере)запуска networkd вернуть ip rule sing-box и VPN клиники (событие, не таймер)\n'
            '[Service]\nExecStartPost=-+%s/ra-egress.sh heal\n') % LIB
    needrestart = ('# RemoteAgents: needrestart не перезапускает systemd-networkd (перезапуск стирает ip rule sing-box/VPN клиники)\n'
                   '$nrconf{override_rc}{qr(^systemd-networkd)} = 0;\n')
    return {NETWORKD_KEEP: keep, NETWORKD_HEAL: heal, NEEDRESTART: needrestart,
            '/etc/systemd/system/ra-egress-lock.service': lock,
            '/etc/systemd/system/' + SINGBOX_UNIT + '.d/ra-egress.conf': dropin}


def script(egress):
    return '''#!/bin/bash
# Генерируется server-apply (egress_lock). Не редактировать. Режим: %(mode)s
set -u
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
RUN=/run/ra-egress
PEND=%(pend)s
state() {
  mkdir -p "$RUN"
  tmp=$(mktemp "$RUN/.state.XXXXXX") || return 0
  lock=absent; nft list table inet %(table)s >/dev/null 2>&1 && lock=loaded
  printf '{"singBox":"%%s","lock":"%%s","mode":"%(mode)s","result":"%%s","exitStatus":"%%s","at":%%s}\\n' \\
    "$1" "$lock" "${SERVICE_RESULT:-}" "${EXIT_STATUS:-}" "$(date +%%s)" > "$tmp"
  chmod 644 "$tmp"; mv -f "$tmp" "$RUN/state"
}
case "${1:-}" in
state)
  case "${2:-}" in
    up) state up ;;
    down) state down
      logger -p daemon.crit -t ra-egress "sing-box остановлен (${SERVICE_RESULT:-?}); интернет сервера закрыт замком до перезапуска" ;;
    lock) if systemctl is-active --quiet %(unit)s; then state up; else state down; fi ;;
    *) echo "usage: $0 state up|down|lock" >&2; exit 2 ;;
  esac ;;
heal)
  # Вызывается из ExecStartPost systemd-networkd. networkd при старте сносит чужие ip rule: если sing-box активен,
  # а правила 9000 нет — перезапуск sing-box (и активных remoteagents-lan@*) возвращает их. --no-block: без взаимной блокировки с networkd.
  systemctl is-active --quiet %(unit)s || exit 0
  ip -4 rule show | grep -q '^9000:' && exit 0
  logger -t ra-egress "networkd стёр ip rule выхода; перезапуск sing-box и VPN клиники"
  systemctl try-restart --no-block %(unit)s
  for u in $(systemctl list-units 'remoteagents-lan@*' --state=active --no-legend --plain | awk '{print $1}'); do
    systemctl try-restart --no-block "$u"
  done ;;
rollback)
  [ -d "$PEND" ] || exit 0
  logger -t ra-egress "откат замка выхода"
  restored_nft=0
  while read -r op path; do
    [ -n "$path" ] || continue
    case "$op" in
      R) mkdir -p "$(dirname "$path")"; cp -p "$PEND/files$path" "$path"; [ "$path" = "%(etc)s/nft.conf" ] && restored_nft=1 ;;
      D) rm -f "$path" ;;
    esac
  done < "$PEND/restore.list"
  systemctl daemon-reload
  if [ "$restored_nft" = 1 ]; then nft -f %(etc)s/nft.conf
  else nft delete table inet %(table)s 2>/dev/null; systemctl disable ra-egress-lock.service 2>/dev/null; fi
  systemctl restart %(unit)s
  systemctl stop %(rb)s.timer 2>/dev/null
  rm -rf "$PEND"
  state up ;;
*) echo "usage: $0 state|heal|rollback" >&2; exit 2 ;;
esac
''' % dict(mode=egress['mode'], pend=PENDING, table=TABLE, unit=SINGBOX_UNIT, etc=ETC, rb=ROLLBACK_UNIT)


def files(egress, singbox_text):
    data = {ETC + '/nft.conf': (nft(egress), 0o644), ETC + '/egress.json': (egress_text(egress), 0o644), LIB + '/ra-egress.sh': (script(egress), 0o755), SINGBOX: (singbox_text, None)}
    for path, text in units(egress).items():
        data[path] = (text, 0o644)
    return data


def egress_text(egress):
    """Каноничная запись egress.json (одна для server-apply и ra-egress): sort_keys, чтобы повторный apply был идемпотентен."""
    return json.dumps(egress, indent=2, ensure_ascii=False, sort_keys=True) + '\n'


def singbox_text(config):
    return json.dumps(config, indent=2, ensure_ascii=False) + '\n'


# ---------- проверки и применение ----------
def verify(engine, egress, proxy):
    """(ok, причина): выход через прокси == exitIp; напрямую не проходит (proxy-only)."""
    s = engine.s
    if not s.active(SINGBOX_UNIT):
        return False, 'sing-box не запущен'
    if s.run(['nft', 'list', 'table', 'inet', TABLE], check=False).returncode:
        return False, 'нет таблицы nftables ' + TABLE
    url = proxy.get('checkUrl') or 'https://ifconfig.me'
    got = s.run(['curl', '--disable', '--fail', '--silent', '--max-time', '15', url], check=False)
    if got.returncode != 0 or got.stdout.strip() not in egress['exitIps']:
        return False, 'через прокси не получен IP из egress.exitIps'
    if egress['mode'] == 'proxy-only':
        # Обычный пользователь, привязка к внешнему интерфейсу: замок должен это закрыть.
        leak = s.run(['runuser', '-u', 'nobody', '--', 'curl', '--disable', '--silent', '--max-time', '5', '--interface',
                      engine.default_iface(), '-o', '/dev/null', 'https://1.1.1.1'], check=False)
        if leak.returncode == 0:
            return False, 'прямой выход мимо прокси не закрыт'
        return True, 'выход только через прокси: IP из exitIps; прямой выход закрыт'
    return True, 'режим observe: нарушения только в журнале (ra-egress-drop)'


SET_LINE = re.compile(r'^    (?:meta skuid "[^"]*"|socket cgroupv2 level 2 "[^"]*") ip daddr \{ ([^}]*) \} accept$', re.M)


def installed_exits(text):
    """Адреса, которым разрешён выход sing-box, из установленного nft.conf (None — нет строки)."""
    found = SET_LINE.search(text)
    return sorted(x.strip() for x in found.group(1).split(',')) if found else None


def _same(s, path, text, mode):
    p = s.path(path)
    if p.exists() and path.endswith('/egress.json'):   # прежние записи были с другим порядком ключей — сравнивать как JSON
        try:
            if json.loads(p.read_text()) == json.loads(text):
                text = p.read_text()
        except ValueError:
            pass
    return p.exists() and p.read_text() == text and (mode is None or p.stat().st_mode & 0o777 == mode)


def reconcile(engine, apply):
    egress, proxy, s = engine.config['egress'], engine.config.get('proxyOut', {}), engine.s
    live = s.read(SINGBOX)
    require(isinstance(live, dict), 'Нет /etc/sing-box/config.json: сначала настройте выход (proxyOut/serverNetwork).')
    candidate, changes = patch_singbox(live, egress)
    wanted = files(egress, singbox_text(candidate))
    nft_now = s.path(ETC + '/nft.conf')
    if nft_now.exists() and not s.path(PENDING).exists():
        have = installed_exits(nft_now.read_text())
        want = sorted(set(egress['exitIps']) | set(egress.get('proxyServerIps', [])))
        require(have is None or have == want,
                'Смена прокси-выхода (egress.exitIps/proxyServerIps) только через `ra-egress set-proxy` (пароль ra-egress); мастер-конфиг не применён.')
    if s.path(PENDING).exists():
        if apply and engine.ssh_checked:
            ok, reason = verify(engine, egress, proxy)
            if not ok:
                s.run(['bash', s.path(LIB + '/ra-egress.sh'), 'rollback'], check=False, change=True)
                return engine.row('egressLock', 'blocked', 'откат: ' + reason)
            s.run(['systemctl', 'stop', ROLLBACK_UNIT + '.timer'], check=False, change=True)
            s.run(['rm', '-rf', s.path(PENDING)], change=True)
            return engine.row('egressLock', 'ready', 'подтверждено; ' + reason)
        return engine.row('egressLock', 'pending', 'ждёт нового SSH и повторного apply --confirm-ssh-checked; автооткат через %d с' % ROLLBACK_SECONDS)
    differs = [p for p, (text, mode) in wanted.items() if p != SINGBOX and not _same(s, p, text, mode)]
    if live != candidate:
        differs.append(SINGBOX)
    if not differs:
        ok, reason = verify(engine, egress, proxy)
        return engine.row('egressLock', 'ready' if ok else 'blocked', ('уже так; ' + reason) if ok else reason + '; нужен apply')
    summary = 'режим %s; %s; nft %s, сторож sing-box (Restart=always); автооткат %d с без подтверждения' % (
        egress['mode'], describe(changes), TABLE, ROLLBACK_SECONDS)
    if not apply:
        return engine.row('egressLock', 'change', 'будет применено: ' + summary)
    ok, reason = engine.egress_settle(10)
    require(ok, 'Выход через прокси сейчас не подтверждён; замок не ставится: ' + reason)
    engine.install_code()
    restore = []
    for path in wanted:
        p = s.path(path)
        if p.exists():
            s.write(PENDING + '/files' + path, p.read_bytes(), p.stat().st_mode & 0o777)  # cp -p вернёт и права
            restore.append('R ' + path)
        else:
            restore.append('D ' + path)
    s.write(PENDING + '/restore.list', '\n'.join(restore) + '\n', 0o600)
    mode = s.path(SINGBOX).stat().st_mode & 0o777
    s.write(PENDING + '/candidate.json', wanted[SINGBOX][0], 0o600)
    s.run(['sing-box', 'check', '-c', s.path(PENDING + '/candidate.json')])
    # Таймер отката — до любых изменений сети; снимается только подтверждением.
    s.run(['systemd-run', '--unit', ROLLBACK_UNIT, '--on-active=%ds' % ROLLBACK_SECONDS, '--timer-property=AccuracySec=1s',
           'bash', LIB + '/ra-egress.sh', 'rollback'], change=True)
    try:
        for path, (text, fmode) in wanted.items():
            s.write(path, text, mode if fmode is None else fmode)
        s.run(['systemctl', 'daemon-reload'], change=True)
        s.run(['systemctl', 'enable', 'ra-egress-lock.service'], change=True)
        s.run(['systemctl', 'restart', 'ra-egress-lock.service'], change=True)   # замок первым: fail-closed
        s.run(['systemctl', 'restart', SINGBOX_UNIT], change=True)
        ok, reason = verify(engine, egress, proxy)
        require(ok, reason)
    except Exception as exc:
        s.run(['bash', s.path(LIB + '/ra-egress.sh'), 'rollback'], check=False, change=True)
        return engine.row('egressLock', 'blocked', 'откат: ' + (str(exc) if isinstance(exc, Error) else 'проверка выхода не прошла'))
    return engine.row('egressLock', 'pending', 'применено (%s); ждёт нового SSH и повторного apply --confirm-ssh-checked; автооткат через %d с' % (summary, ROLLBACK_SECONDS))
