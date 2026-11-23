#!/usr/bin/env python3
"""Прототип: доходит ли ПК до ЛВС клиники через sparfum и наш сервер, без изменения системной сети.
Свой sing-box только с SOCKS на 127.0.0.1, outbound из настроек RemoteAgents (auto: entry/relay/hop), TCP-проверки через SOCKS.
Стандартная библиотека, Python 3.8+. Выход: 0 - вся ЛВС OK хотя бы в одном режиме, 1 - нет, 2 - ошибка настройки/запуска."""
import argparse, collections, copy, glob, json, os, re, select, shutil, socket, ssl, struct, subprocess, sys, tempfile, threading, time
SECRET_KEYS = ('uuid', 'password', 'private_key', 'short_id', 'public_key', 'private_key_passphrase', 'path')
NOWIN = 0x08000000 if os.name == 'nt' else 0  # CREATE_NO_WINDOW
SOCKS_ERR = {1: 'сбой сервера', 2: 'запрещено', 3: 'сеть недоступна', 4: 'узел недоступен', 5: 'отказ в соединении', 6: 'TTL истёк'}
KINDS = ['hy2', 'hy2obfs', 'tuic', 'trojan', 'reality', 'shadowtls', 'ws-direct', 'ws-cdn']
PROTO = {22: 'ssh', 443: 'tls', 8443: 'tls', 80: 'http', 8080: 'http', 8090: 'http'}  # чем подтверждать обмен с целью

class Fail(Exception): pass

def read_json(path):
    try:
        with open(path, encoding='utf-8-sig') as f:  # PowerShell пишет BOM
            return json.load(f)
    except (OSError, ValueError) as e:
        raise Fail('не прочитать JSON %s (%s)' % (os.path.basename(str(path)), e.__class__.__name__))

def load_settings(args):
    """-> (outbounds канала, SSH-профиль, config.json). Как Read-TransportSettings (transport/Transport.Common.ps1 ~609)."""
    if args.outbound_json:
        d = read_json(args.outbound_json)
        d = d.get('outbounds', []) if isinstance(d, dict) and 'outbounds' in d else d
        return ([d] if isinstance(d, dict) else list(d)), {}, {}
    path = args.settings or (os.path.join(args.home, 'config.json') if args.home else '')
    if not os.path.isfile(path):
        raise Fail('нет файла настроек (%s): укажите --settings, --home или --outbound-json' % (path or 'LOCALAPPDATA не задан'))
    d, cfg = read_json(path), {}
    if 'outbounds' not in d:  # это config.json: transport.channelPath -> channel.json, transport.profilePath -> SSH-профиль
        cfg, cp = d, (d.get('transport') or {}).get('channelPath')
        if not cp:
            raise Fail('в %s нет transport.channelPath (программа не настроена)' % path)
        d = read_json(cp)
    pp = (cfg.get('transport') or {}).get('profilePath')
    return list(d.get('outbounds') or []), (read_json(pp) if pp and os.path.isfile(pp) else {}), cfg

def find_singbox(args, cfg):
    if args.singbox:
        return args.singbox
    home = args.home or ''  # порядок как в Ensure-WizardTransportBinary (build/Wizard.Server.ps1) и PinnedTransport.cs
    c = [(cfg.get('transport') or {}).get('singBoxPath'), os.path.join(home, 'transport-bin', 'sing-box.exe')]
    c += sorted(glob.glob(os.path.join(home, 'bundle', '*', 'transport', 'sing-box.exe')), reverse=True)
    found = next((p for p in c if os.name == 'nt' and p and os.path.isfile(p)), None) or shutil.which('sing-box')
    if not found:
        raise Fail('sing-box не найден: укажите --singbox')
    return found

def set_algs(ssh):
    """sing-box 1.14 берёт host_key_algorithms до проверки host_key (Set-TransportHostKeyAlgorithms)."""
    algs = [a for k in ssh.get('host_key') or [] for a in (['rsa-sha2-512', 'rsa-sha2-256'] if k.split()[0] == 'ssh-rsa' else [k.split()[0]])]
    return dict(ssh, host_key_algorithms=algs) if algs else ssh

def entry_outbounds(e, name):
    """Узел входа rd-entry на sparfum: {вид: (outbounds, final)} - как в Get-TransportCandidates (Transport.Common.ps1 ~760)."""
    x, s, p = e['secrets'], e['server'], e['ports']
    tls = {'enabled': True, 'server_name': e['sni'], 'insecure': bool(e.get('insecure'))}
    h3, u = dict(tls, alpn=['h3']), {'enabled': True, 'fingerprint': 'chrome'}
    cover = {'enabled': True, 'server_name': e['cover'], 'utls': u}
    r = {'hy2': {'type': 'hysteria2', 'server_port': p['hy2'], 'password': x['hy2'], 'tls': h3},
         'hy2obfs': {'type': 'hysteria2', 'server_port': p['hy2_obfs'], 'password': x['hy2'], 'tls': h3,
                     'obfs': {'type': 'salamander', 'password': x['hy2_obfs']}},
         'tuic': {'type': 'tuic', 'server_port': p['tuic'], 'uuid': x['tuic_uuid'], 'password': x['tuic'], 'congestion_control': 'bbr', 'tls': h3},
         'trojan': {'type': 'trojan', 'server_port': p['trojan'], 'password': x['trojan'], 'tls': tls},
         'reality': {'type': 'vless', 'server_port': p['reality'], 'uuid': x['vless_uuid'], 'flow': 'xtls-rprx-vision',
                     'tls': dict(cover, reality={'enabled': True, 'public_key': x['reality_public'], 'short_id': x['short_id']})}}
    if x.get('ws_path'):
        def wsv(srv, d, insecure):
            tl = dict({'enabled': True, 'server_name': d, 'alpn': ['http/1.1'], 'utls': u}, **({'insecure': True} if insecure else {}))
            return {'type': 'vless', 'server': srv, 'server_port': 443, 'uuid': x['ws_uuid'], 'tls': tl, 'transport': {
                'type': 'ws', 'path': x['ws_path'], 'max_early_data': 2048, 'early_data_header_name': 'Sec-WebSocket-Protocol', 'headers': {'Host': d}}}
        r['ws-direct'] = wsv(s, e.get('domain') or e['sni'], True)
        if e.get('domain'):
            r['ws-cdn'] = wsv(e['domain'], e['domain'], False)
    out = {k: ([dict(o, tag=k + '-' + name, server=o.get('server', s), server_port=int(o['server_port']))], k + '-' + name) for k, o in r.items()}
    st = {'type': 'shadowtls', 'tag': 'stls-' + name, 'server': s, 'server_port': int(p['shadowtls']), 'version': 3, 'password': x['shadowtls'], 'tls': cover}
    ss = {'type': 'shadowsocks', 'tag': 'shadowtls-' + name, 'method': '2022-blake3-aes-128-gcm', 'password': x['ss'], 'detour': st['tag']}
    out['shadowtls'] = ([st, ss], ss['tag'])
    return out

def run_text(cmd):
    try:
        return subprocess.run(cmd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10, creationflags=NOWIN).stdout.decode('utf-8', 'replace')
    except (OSError, subprocess.SubprocessError):
        raise Fail('не запустить ' + os.path.basename(cmd[0]))

def hop_outbound(hop, prof, home):
    """SSH-переход (sparfum) как в программе (Transport.Common.ps1 ~764-780): параметры из локального `ssh -G`, ключи хоста из known_hosts/hostKey."""
    ssh = next((c for c in (prof.get('sshExecutable'), os.path.join(home or '', 'transport-bin', 'openssh', 'ssh.exe'), shutil.which('ssh'))
                if c and os.path.isfile(c)), None)
    kh, addr = hop.get('knownHostsPath'), str(hop.get('ssh') or hop.get('alias') or '')
    if not ssh or (kh and not os.path.isfile(kh)):
        raise Fail('нет ssh.exe или known_hosts SSH-перехода')
    a = ['-o', 'BatchMode=yes', '-o', 'ConnectTimeout=8', '-o', 'ForwardAgent=no', '-o', 'StrictHostKeyChecking=yes']
    a += ['-F', hop['configPath']] if hop.get('configPath') else []
    a += ['-i', hop['keyFile'], '-o', 'IdentitiesOnly=yes'] if hop.get('keyFile') else []
    a += ['-o', 'UserKnownHostsFile="%s"' % kh.replace('\\', '/'), '-o', 'GlobalKnownHostsFile=none'] if kh else []
    m = re.match(r'^(?:([a-z_][a-z0-9_-]{0,31})@)?([a-zA-Z0-9][a-zA-Z0-9.-]{0,252}):(\d{1,5})$', addr)
    if m:  # "[user@]host:port" - порт и пользователь отдельными параметрами
        a += (['-l', m.group(1)] if m.group(1) else []) + ['-p', m.group(3)]
        addr = m.group(2)
    if not addr or addr.startswith('-') or '\n' in addr:
        raise Fail('неверный SSH-алиас')
    g, uh = {}, os.environ.get('USERPROFILE') or os.path.expanduser('~')
    for line in run_text([ssh, '-n', '-G'] + a + [addr]).splitlines():
        g.setdefault(line.partition(' ')[0], next((a or b for a, b in re.findall(r'"([^"]*)"|(\S+)', line.partition(' ')[2])), ''))  # первая директива и первое значение (с учётом кавычек) побеждают
    ex = lambda p: re.sub(r'^~(?=[\\/]|$)', lambda _: uh, p.replace('%d', uh))
    if not all(g.get(k) for k in ('hostname', 'user', 'identityfile', 'port')):
        raise Fail('неполный SSH-алиас (ssh -G)')
    name = g['hostname'] if g['port'] == '22' else '[%s]:%s' % (g['hostname'], g['port'])
    if kh or not hop.get('hostKey'):
        kg = os.path.join(os.path.dirname(ssh), 'ssh-keygen.exe' if os.name == 'nt' else 'ssh-keygen')
        known = kh or ex(g.get('userknownhostsfile') or '~/.ssh/known_hosts')
        text = run_text([kg if os.path.isfile(kg) else 'ssh-keygen', '-F', name, '-f', known])
        keys = [m.group(1) for m in re.finditer(r'^\S+\s+((?:ssh-|ecdsa-)[^ ]+\s+[A-Za-z0-9+/=]+)', text, re.M)]
    else:
        keys = [hop['hostKey']] if isinstance(hop['hostKey'], str) else [k for k in hop['hostKey'] if isinstance(k, str)]
    if not keys:
        raise Fail('нет закреплённого ключа хоста SSH-перехода')
    return set_algs({'type': 'ssh', 'tag': 'hop-' + hop['name'], 'server': g['hostname'], 'server_port': int(g['port']), 'user': g['user'],
                     'private_key_path': hop.get('keyFile') or ex(g['identityfile']), 'host_key': keys})

def build_modes(outs, prof, cfg, args, home):
    """-> ({метка: (outbounds, final)}, {метка: причина пропуска}). auto = только пути через sparfum, прямые - по явному --mode."""
    t, sv = cfg.get('transport') or {}, args.server or prof.get('serverAddress')
    srv = {'server': sv} if sv else {}
    vl, modes, miss = next((o for o in outs if o.get('type') == 'vless'), None), {}, {}
    hops = list(t.get('hops') or [])
    route = t.get('serverRoute') or (cfg.get('wizard') or {}).get('serverRoute') or {}  # сохранённый маршрут мастера (Transport.Common.ps1 ~712)
    if route.get('used') == 'hop' and route.get('hop'):
        h = dict(route['hop'], name='wizard-server-route', enabled=True, configPath=prof.get('configPath'))
        if not h.get('knownHostsPath') and prof.get('knownHostsPath'):
            h['knownHostsPath'] = os.path.join(os.path.dirname(prof['knownHostsPath']), 'known_hosts-hop')
        hops = [x for x in hops if x.get('name') != h['name']] + [h]

    def vless(tag, **kw):  # копия VLESS канала (как $v в Get-TransportCandidates), без detour
        return dict({k: v for k, v in copy.deepcopy(vl).items() if k != 'detour'}, tag=tag, **kw)
    for kind, items in (('entry', t.get('entries')), ('relay', t.get('relays')), ('hop', hops)):
        for it in (items or []) if args.mode in ('auto', kind) else []:
            if not it or it.get('enabled') is False:
                continue
            try:
                n = it['name']
                if kind == 'entry':
                    e = read_json(os.path.join(t.get('cacheRoot') or home or '', 'secrets', 'entries', n + '.json'))
                    for k, v in entry_outbounds(e, n).items():
                        if k in (args.kinds or it.get('kinds') or KINDS):
                            modes['entry:%s/%s' % (n, k)] = v
                    continue
                if not vl:
                    raise KeyError('в channel нет VLESS')
                if kind == 'relay':
                    modes['relay:' + n] = ([vless('vless-relay-' + n, server=it.get('host') or it['server'], server_port=int(it['port']))], 'vless-relay-' + n)
                else:
                    h = hop_outbound(it, prof, home)
                    modes['hop:' + n] = ([h, vless('vless-sshhop-' + n, detour=h['tag'], **srv)], 'vless-sshhop-' + n)
            except (KeyError, TypeError, ValueError, Fail) as e:
                miss['%s:%s' % (kind, it.get('name'))] = 'пропущен: ' + (str(e.args[0]) if e.args else e.__class__.__name__)
    if args.mode == 'vless' and vl:
        modes['vless'] = ([vless('vless-direct', **srv)], 'vless-direct')
    ssh = next((o for o in outs if o.get('type') == 'ssh'), None)
    if args.mode == 'ssh' and ssh:
        modes['ssh'] = ([set_algs(dict({k: v for k, v in ssh.items() if k != 'detour'}, tag='ssh-direct', **srv))], 'ssh-direct')
    if args.mode in ('vless', 'ssh') and args.mode not in modes:
        miss[args.mode] = 'в настройках нет такого outbound'
    return modes, miss

def make_config(outs, final, port):  # log.level=info: строка "sing-box started" - событие готовности (при warn её нет)
    return {'log': {'level': 'info'}, 'inbounds': [{'type': 'mixed', 'tag': 'poc-in', 'listen': '127.0.0.1', 'listen_port': port}],
            'outbounds': copy.deepcopy(outs), 'route': {'final': final}}

def strings(o):
    if isinstance(o, str):
        yield o
    for v in (o.values() if isinstance(o, dict) else o if isinstance(o, list) else ()):
        yield from strings(v)

def mask(o, found=None):
    """Копия, где секретные поля скрыты целиком (любого типа: строка, список, объект); их строки попадают в found для чистки вывода."""
    if isinstance(o, dict):
        for k in SECRET_KEYS:
            if found is not None and k in o:
                found.update(p for x in strings(o[k]) for p in [x] + x.splitlines() if p.strip())
        return {k: '***' if k in SECRET_KEYS else mask(v, found) for k, v in o.items()}
    return [mask(x, found) for x in o] if isinstance(o, list) else o

def scrub(text, secrets):
    for x in sorted(secrets, key=len, reverse=True):
        text = text.replace(x, '***') if len(x) >= 4 else re.sub(r'(?<![\w-])%s(?![\w-])' % re.escape(x), '***', text)  # короткие - только целыми токенами
    return text

def recv_until(s, dl, done, step=4096):
    """Накапливает данные до done(buf) или конца потока; весь приём - в пределах одного deadline dl (предохранитель от зависания цели)."""
    buf = b''
    while not done(buf):
        if dl - time.time() <= 0:
            raise socket.timeout()
        s.settimeout(dl - time.time())
        c = s.recv(step)
        if not c:
            break
        buf += c
    return buf

def recvn(s, n, dl):
    b = recv_until(s, dl, lambda x: len(x) >= n, 1)  # по байту: не съесть данные цели, идущие сразу за ответом SOCKS
    if len(b) < n:
        raise EOFError()
    return b

def tls_probe(s, dl, ms):
    """ClientHello без проверки сертификата; OK только по завершённому рукопожатию, ожидание - select до deadline."""
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.check_hostname, ctx.verify_mode = False, ssl.CERT_NONE
    w = ctx.wrap_socket(s, do_handshake_on_connect=False)
    try:
        w.setblocking(False)
        while True:
            try:
                w.do_handshake()
                return True, ms(), 'TLS ' + str(w.version())
            except (ssl.SSLWantReadError, ssl.SSLWantWriteError) as e:
                want = ([w], []) if isinstance(e, ssl.SSLWantReadError) else ([], [w])
                if not any(select.select(want[0], want[1], [], max(dl - time.time(), 0))):
                    raise socket.timeout()
            except ssl.SSLError as e:
                return False, ms(), 'TLS: ' + str(getattr(e, 'reason', None) or e)[:40]
    finally:
        w.close()

def check(proxy_port, target, timeout):
    """SOCKS5 CONNECT через локальный sing-box + обмен с целью (22: баннер SSH-, 443: TLS, HTTP-порты: GET /). Один deadline на всё.
    -> (True|False|None, мс, причина); None - соединение есть, но ответ цели не подтверждён (протокол порта неизвестен)."""
    host, _, port = target.rpartition(':')
    port, t0, stage = int(port), time.time(), ['SOCKS']
    dl, s = t0 + timeout, None
    ms = lambda: int((time.time() - t0) * 1000)
    try:
        s = socket.create_connection(('127.0.0.1', proxy_port), timeout=timeout)
        s.sendall(b'\x05\x01\x00')
        if recvn(s, 2, dl) != b'\x05\x00':
            return False, 0, 'SOCKS: отказ'
        a = b'\x01' + socket.inet_aton(host) if re.match(r'^\d+\.\d+\.\d+\.\d+$', host) else b'\x03' + bytes([len(host)]) + host.encode()
        s.sendall(b'\x05\x01\x00' + a + struct.pack('>H', port))
        head = recvn(s, 4, dl)
        if head[1] != 0:
            return False, ms(), SOCKS_ERR.get(head[1], 'код SOCKS %d' % head[1])
        recvn(s, {1: 6, 4: 18}.get(head[3]) or recvn(s, 1, dl)[0] + 2, dl)  # адрес в ответе не нужен
        stage[0], kind = 'ответ цели', PROTO.get(port)
        if kind == 'ssh':
            b = recv_until(s, dl, lambda x: b'\n' in x)
            if b.startswith(b'SSH-') and b'\n' in b:
                return True, ms(), 'баннер ' + b.split(b'\n')[0].decode('ascii', 'replace').strip()[:40]
            return False, ms(), 'нет баннера SSH-' if b else 'закрыто без ответа'
        if kind == 'http':
            s.sendall(b'GET / HTTP/1.0\r\nHost: ' + host.encode() + b'\r\n\r\n')
            b = recv_until(s, dl, lambda x: b'\n' in x or len(x) >= 12)
            if b.startswith(b'HTTP/'):
                return True, ms(), 'ответ ' + b.split(b'\r')[0].split(b'\n')[0].decode('ascii', 'replace')[:30]
            return False, ms(), 'ответ не HTTP' if b else 'закрыто без ответа'
        if kind == 'tls':
            return tls_probe(s, dl, ms)
        return None, ms(), 'соединение есть, ответ не подтверждён'
    except socket.timeout:
        return False, ms(), 'таймаут (%s)' % stage[0]
    except (EOFError, ConnectionResetError):
        return False, ms(), 'соединение сброшено'
    except OSError as e:
        return False, ms(), str(e)[:60]
    finally:
        s and s.close()

def run_mode(label, outs, final, singbox, args):
    tmp, proc, pt, secrets = tempfile.mkdtemp(prefix='lanpoc-'), None, None, set()
    mask(outs, secrets)
    fail = lambda why: ([(label, 'запуск sing-box', False, 0, why)], False)
    try:
        with socket.socket() as sk:
            sk.bind(('127.0.0.1', 0))
            port = sk.getsockname()[1]
        cfg = os.path.join(tmp, 'config.json')
        with os.fdopen(os.open(cfg, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), 'w') as f:
            json.dump(make_config(outs, final, port), f)
        try:
            proc = subprocess.Popen([singbox, 'run', '-c', cfg], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
                                    cwd=tmp, creationflags=NOWIN)
        except OSError as e:
            return fail(e.__class__.__name__)
        tail, started, ready = collections.deque(maxlen=6), [], threading.Event()

        def pump():  # события: строка запуска sing-box и конец потока (процесс вышел); журнал чистится построчно, до любой обрезки
            for raw in iter(proc.stderr.readline, b''):
                line = scrub(raw.decode('utf-8', 'replace'), secrets).strip()
                tail.append(line)
                if 'sing-box started' in line:
                    started.append(1)
                    ready.set()
            ready.set()
        pt = threading.Thread(target=pump, daemon=True)
        pt.start()
        # Предохранитель: других событий готовности у sing-box нет; 3 с только прекращают ожидание, успех объявляет строка запуска
        # (или прямая проверка порта, если формат строки изменится), но не истечение времени.
        ready.wait(3)
        if not started:
            try:
                socket.create_connection(('127.0.0.1', port), 0.5).close()
            except OSError:
                return fail(' | '.join(tail)[-300:] or 'sing-box не запустился')
        names, res = args.targets + [args.control], [None] * (len(args.targets) + 1)
        th = [threading.Thread(target=lambda i=i: res.__setitem__(i, check(port, names[i], args.timeout)), daemon=True) for i in range(len(names))]
        [t.start() for t in th]
        [t.join(args.timeout + 2) for t in th]  # предохранитель: сами проверки уже ограничены общим deadline
        return [(label, ('контроль ' if i == len(args.targets) else '') + n) + (res[i] or (False, 0, 'не завершено')) for i, n in enumerate(names)], True
    finally:
        if proc is not None and proc.poll() is None:
            proc.kill()  # нечего корректно завершать: временный конфиг и SOCKS без состояния
            proc.wait(3)
        if proc is not None:
            pt and pt.join(2)  # поток чтения получил конец потока после завершения процесса
            proc.stderr.close()
        shutil.rmtree(tmp, ignore_errors=True)

def main(argv=None):
    ap = argparse.ArgumentParser(description='Проверка доступа к ЛВС клиники через sparfum и сервер (свой sing-box, SOCKS только на 127.0.0.1)')
    la = os.environ.get('LOCALAPPDATA')
    ap.add_argument('--singbox')
    ap.add_argument('--settings', help='config.json программы или channel.json (по умолчанию <home>\\config.json)')
    ap.add_argument('--home', default=os.path.join(la, 'RemoteAgents') if la else None, help='папка RemoteAgents (%%LOCALAPPDATA%%\\RemoteAgents)')
    ap.add_argument('--outbound-json', help='файл с outbound sing-box (объект, список или {"outbounds": [...]}); только прямые --mode vless|ssh')
    ap.add_argument('--server', help='переопределить адрес сервера (vless/ssh/hop)')
    ap.add_argument('--mode', choices=['auto', 'entry', 'relay', 'hop', 'vless', 'ssh'], default='auto')
    ap.add_argument('--kinds', type=lambda v: v.split(','), help='виды entry: ' + ','.join(KINDS))
    ap.add_argument('--targets', type=lambda v: [x.strip() for x in v.split(',') if x.strip()], default='192.168.88.244:22,192.168.87.188:443,192.168.88.245:8090')
    ap.add_argument('--control', default='1.1.1.1:443')
    ap.add_argument('--timeout', type=float, default=3, help='общий срок на проверку одной цели, с')
    ap.add_argument('--print-config', action='store_true', help='показать конфиги с замаскированными секретами и выйти')
    args = ap.parse_args(argv)
    try:
        if not all(re.match(r'^[^:\s]+:\d{1,5}$', t) for t in args.targets + [args.control]):
            raise Fail('цели и контроль - в виде host:port')
        outs, prof, cfg = load_settings(args)
        modes, miss = build_modes(outs, prof, cfg, args, args.home)
        if not modes:
            raise Fail('нет доступных режимов: ' + ('; '.join('%s - %s' % kv for kv in miss.items()) or 'в настройках нет entries/relays/hops'))
        if args.print_config:
            for n, (o, final) in modes.items():
                print('# режим %s\n%s' % (n, json.dumps(mask(make_config(o, final, 0)), ensure_ascii=False, indent=2)))
            return 0
        singbox = find_singbox(args, cfg)
    except Fail as e:
        print('Ошибка настройки: %s' % e)
        return 2
    rows, passed, ran = [], [], False
    try:
        for n, (o, final) in modes.items():
            r, started = run_mode(n, o, final, singbox, args)
            rows, ran = rows + r, ran or started
            if started and all(x[2] is True for x in r if not x[1].startswith('контроль ')):
                passed.append(n)
    except KeyboardInterrupt:
        print('Прервано (Ctrl+C), sing-box остановлен.')
        return 2
    rows += [(n, '-', False, 0, why) for n, why in miss.items()]
    w = max(len(x[0]) for x in rows), max(len(x[1]) for x in rows)
    print('%-*s | %-*s | %-5s | %5s | %s' % (w[0], 'режим', w[1], 'цель', 'итог', 'мс', 'причина'))
    for m, tgt, ok, ms, why in rows:
        print('%-*s | %-*s | %-5s | %5d | %s' % (w[0], m, w[1], tgt, {True: 'OK', False: 'FAIL', None: 'СОЕД.'}[ok], ms, why))
    if passed:
        print('ИТОГ: ЛВС клиники достижима (режимы: %s).' % ', '.join(passed))
        return 0
    if not ran:
        return print('ИТОГ: sing-box не удалось запустить ни в одном режиме - см. причины выше.') or 2
    ctl = any(x[1].startswith('контроль ') and x[2] is True for x in rows)
    print('ИТОГ: ЛВС не достижима (СОЕД. = соединение есть, ответ цели не подтверждён: не успех). ' + ('Туннель работает (контроль OK), но адреса клиники не отвечают: проверьте маршрут ЛВС на сервере.'
          if ctl else 'Туннель не работает ни в одном режиме (контрольный адрес тоже недоступен).'))
    return 1

if __name__ == '__main__':
    sys.exit(main())
