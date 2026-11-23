#!/usr/bin/env python3
"""Прототип: доходит ли ПК до ЛВС клиники через sparfum и наш сервер, без изменения системной сети.
Свой sing-box только с SOCKS на 127.0.0.1, outbound из настроек RemoteAgents (auto: entry/relay/hop), TCP-проверки через SOCKS.
Стандартная библиотека, Python 3.8+. Выход: 0 - вся ЛВС OK хотя бы в одном режиме, 1 - нет, 2 - ошибка настройки/запуска."""
import argparse, copy, glob, json, os, re, shutil, socket, struct, subprocess, sys, tempfile, threading, time
SECRET_KEYS = ('uuid', 'password', 'private_key', 'short_id', 'public_key', 'private_key_passphrase', 'path')
NOWIN = 0x08000000 if os.name == 'nt' else 0  # CREATE_NO_WINDOW
SOCKS_ERR = {1: 'сбой сервера', 2: 'запрещено', 3: 'сеть недоступна', 4: 'узел недоступен', 5: 'отказ в соединении', 6: 'TTL истёк'}
KINDS = ['hy2', 'hy2obfs', 'tuic', 'trojan', 'reality', 'shadowtls', 'ws-direct']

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
        cfg = d
        if not (d.get('transport') or {}).get('channelPath'):
            raise Fail('в %s нет transport.channelPath (программа не настроена)' % path)
        d = read_json(d['transport']['channelPath'])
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
    algs = []
    for k in ssh.get('host_key') or []:
        t = k.split()[0]
        algs += ['rsa-sha2-512', 'rsa-sha2-256'] if t == 'ssh-rsa' else [t]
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
        d = e.get('domain') or e['sni']
        ws = {'type': 'ws', 'path': x['ws_path'], 'max_early_data': 2048, 'early_data_header_name': 'Sec-WebSocket-Protocol', 'headers': {'Host': d}}
        r['ws-direct'] = {'type': 'vless', 'server_port': 443, 'uuid': x['ws_uuid'], 'transport': ws,
                          'tls': dict(tls, server_name=d, insecure=True, alpn=['http/1.1'], utls=u)}
    out = {k: ([dict(o, tag=k + '-' + name, server=s, server_port=int(o['server_port']))], k + '-' + name) for k, o in r.items()}
    st = {'type': 'shadowtls', 'tag': 'stls-' + name, 'server': s, 'server_port': int(p['shadowtls']), 'version': 3, 'password': x['shadowtls'], 'tls': cover}
    ss = {'type': 'shadowsocks', 'tag': 'shadowtls-' + name, 'method': '2022-blake3-aes-128-gcm', 'password': x['ss'], 'detour': st['tag']}
    out['shadowtls'] = ([st, ss], ss['tag'])
    return out

def hop_outbound(hop):
    """SSH-переход (sparfum): OpenSSH-конфиг hop.configPath от мастера (HostName/Port/User/IdentityFile) + hop.hostKey."""
    g = {}
    if hop.get('configPath') and os.path.isfile(hop['configPath']):
        with open(hop['configPath'], encoding='utf-8-sig') as f:
            for m in re.finditer(r'^\s*(HostName|Port|User|IdentityFile)\s+(.+?)\s*$', f.read(), re.M | re.I):
                g.setdefault(m.group(1).lower(), m.group(2).strip('"'))
    key = hop.get('keyFile') or g.get('identityfile')
    if not (g.get('hostname') and g.get('user') and key and hop.get('hostKey')):
        raise KeyError('у SSH-перехода нет host/user/ключа/hostKey')
    return set_algs({'type': 'ssh', 'tag': 'hop-' + hop['name'], 'server': g['hostname'], 'server_port': int(g.get('port', 22)),
                     'user': g['user'], 'private_key_path': key, 'host_key': list(hop['hostKey'])})

def build_modes(outs, prof, cfg, args, home):
    """-> ({метка: (outbounds, final)}, {метка: причина пропуска}). auto = только пути через sparfum, прямые - по явному --mode."""
    t, srv = cfg.get('transport') or {}, ({'server': args.server or prof.get('serverAddress')} if (args.server or prof.get('serverAddress')) else {})
    vl, modes, miss = next((o for o in outs if o.get('type') == 'vless'), None), {}, {}
    def vless(tag, **kw):  # копия VLESS канала (как $v в Get-TransportCandidates), без detour
        return dict({k: v for k, v in copy.deepcopy(vl).items() if k != 'detour'}, tag=tag, **kw)
    for kind, key in (('entry', 'entries'), ('relay', 'relays'), ('hop', 'hops')):
        for it in (t.get(key) or []) if args.mode in ('auto', kind) else []:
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
                    h = hop_outbound(it)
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

def make_config(outs, final, port):
    return {'log': {'level': 'warn'}, 'inbounds': [{'type': 'mixed', 'tag': 'poc-in', 'listen': '127.0.0.1', 'listen_port': port}],
            'outbounds': copy.deepcopy(outs), 'route': {'final': final}}

def mask(o, found=None):
    """Копия с секретами -> '***'; найденные значения секретов складываются в found (для чистки вывода sing-box)."""
    if isinstance(o, dict):
        r = {}
        for k, v in o.items():
            if k in SECRET_KEYS and isinstance(v, str):
                found is not None and v and found.add(v)
                r[k] = '***'
            else:
                r[k] = mask(v, found)
        return r
    return [mask(x, found) for x in o] if isinstance(o, list) else o

def recvn(s, n, dl):
    buf = b''
    while len(buf) < n:
        if dl - time.time() <= 0:
            raise socket.timeout()
        s.settimeout(dl - time.time())
        c = s.recv(n - len(buf))
        if not c:
            raise EOFError()
        buf += c
    return buf

def check(proxy_port, target, timeout):
    """SOCKS5 CONNECT через локальный sing-box; для :22 ещё баннер SSH-. -> (ok, мс, причина)."""
    host, _, port = target.rpartition(':')
    t0 = time.time()
    dl, s = t0 + timeout, None
    ms = lambda: int((time.time() - t0) * 1000)
    try:
        s = socket.create_connection(('127.0.0.1', proxy_port), timeout=timeout)
        s.sendall(b'\x05\x01\x00')
        if recvn(s, 2, dl) != b'\x05\x00':
            return False, 0, 'SOCKS: отказ'
        try:
            a = b'\x01' + socket.inet_aton(host)
        except OSError:
            a = b'\x03' + bytes([len(host.encode())]) + host.encode()
        s.sendall(b'\x05\x01\x00' + a + struct.pack('>H', int(port)))
        head = recvn(s, 4, dl)
        if head[1] != 0:
            return False, ms(), SOCKS_ERR.get(head[1], 'код SOCKS %d' % head[1])
        recvn(s, {1: 6, 4: 18}.get(head[3]) or recvn(s, 1, dl)[0] + 2, dl)  # адрес в ответе не нужен
        if port == '22':
            s.settimeout(timeout)
            d = s.recv(64)
            if d.startswith(b'SSH-'):
                return True, ms(), 'баннер ' + d.split(b'\n')[0].decode('ascii', 'replace').strip()[:40]
            return False, ms(), 'нет баннера SSH-' if d else 'закрыто сервером без данных'
        m = ms()
        s.settimeout(0.7)  # VLESS отвечает на CONNECT сразу: ждём, не закроет ли сервер соединение
        try:
            if s.recv(1) == b'':
                return False, m, 'закрыто сервером (цель недоступна?)'
        except socket.timeout:
            pass
        return True, m, 'соединение установлено'
    except socket.timeout:
        return False, int(timeout * 1000), 'таймаут'
    except (EOFError, ConnectionResetError):
        return False, ms(), 'соединение сброшено'
    except OSError as e:
        return False, ms(), str(e)[:60]
    finally:
        s and s.close()

def run_mode(label, outs, final, singbox, args):
    """-> (строки результата, запущен ли sing-box). Всегда убирает процесс и временную папку."""
    tmp, proc, secrets = tempfile.mkdtemp(prefix='lanpoc-'), None, set()
    mask(outs, secrets)
    try:
        with socket.socket() as sk:
            sk.bind(('127.0.0.1', 0))
            port = sk.getsockname()[1]
        cfg, err = os.path.join(tmp, 'config.json'), os.path.join(tmp, 'stderr.txt')
        with os.fdopen(os.open(cfg, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), 'w') as f:
            json.dump(make_config(outs, final, port), f)
        with open(err, 'wb') as ef:
            try:
                proc = subprocess.Popen([singbox, 'run', '-c', cfg], stdin=subprocess.DEVNULL, stdout=ef, stderr=ef, cwd=tmp, creationflags=NOWIN)
            except OSError as e:
                return [(label, 'запуск sing-box', False, 0, e.__class__.__name__)], False
        up, end = False, time.time() + 3
        while not up and time.time() < end and proc.poll() is None:
            try:
                socket.create_connection(('127.0.0.1', port), 0.2).close()
                up = True
            except OSError:
                time.sleep(0.1)
        if not up:
            tail = open(err, encoding='utf-8', errors='replace').read()[-300:]
            for sec in sorted(secrets, key=len, reverse=True):
                tail = tail.replace(sec, '***')
            return [(label, 'запуск sing-box', False, 0, tail.strip().replace('\n', ' | ') or 'порт не открылся за 3 с')], False
        names, res = args.targets + [args.control], [None] * (len(args.targets) + 1)
        def work(i):
            res[i] = check(port, names[i], args.timeout)
        th = [threading.Thread(target=work, args=(i,), daemon=True) for i in range(len(names))]
        [t.start() for t in th]
        [t.join(args.timeout * 2 + 2) for t in th]
        return [(label, ('контроль ' if i == len(args.targets) else '') + n) + (res[i] or (False, 0, 'не завершено')) for i, n in enumerate(names)], True
    finally:
        if proc is not None and proc.poll() is None:
            proc.kill()  # нечего корректно завершать: временный конфиг и SOCKS без состояния
            proc.wait(3)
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
    ap.add_argument('--timeout', type=float, default=3)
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
            if started and all(x[2] for x in r if not x[1].startswith('контроль ')):
                passed.append(n)
    except KeyboardInterrupt:
        print('Прервано (Ctrl+C), sing-box остановлен.')
        return 2
    rows += [(n, '-', False, 0, why) for n, why in miss.items()]
    w = max(len(x[0]) for x in rows), max(len(x[1]) for x in rows)
    print('%-*s | %-*s | %-4s | %5s | %s' % (w[0], 'режим', w[1], 'цель', 'итог', 'мс', 'причина'))
    for m, tgt, ok, ms, why in rows:
        print('%-*s | %-*s | %-4s | %5d | %s' % (w[0], m, w[1], tgt, 'OK' if ok else 'FAIL', ms, why))
    if passed:
        print('ИТОГ: ЛВС клиники достижима (режимы: %s).' % ', '.join(passed))
        return 0
    if not ran:
        print('ИТОГ: sing-box не удалось запустить ни в одном режиме - см. причины выше.')
        return 2
    ctl = any(x[1].startswith('контроль ') and x[2] for x in rows)
    print('ИТОГ: ЛВС не достижима. ' + ('Туннель работает (контроль OK), но адреса клиники не отвечают: проверьте маршрут ЛВС на сервере.'
          if ctl else 'Туннель не работает ни в одном режиме (контрольный адрес тоже недоступен).'))
    return 1

if __name__ == '__main__':
    sys.exit(main())
