#!/usr/bin/env python3
"""ra-egress: смена прокси-выхода сервера ТОЛЬКО с отдельным паролем (Linux-only, root).

passwd            задать пароль (ввод без эха, дважды); на диске только хэш scrypt, root:root 0600.
set-proxy ...     пароль -> копия -> sing-box check -> применение (sing-box + nft-замок) -> проверка выхода -> иначе автооткат.
status            текущий выход без секретов.
Это не защита от root: она не даёт обычным путям (server-apply, ra-issue, правка мастер-конфига) менять прокси случайно.
"""
import argparse
import base64
import getpass
import hashlib
import hmac
import importlib.util
import ipaddress
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time

HERE = Path(__file__).resolve().parent


def _load(name):
    spec = importlib.util.spec_from_file_location(name, HERE / (name + '.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


PASSWORD_FILE = '/etc/remoteagents/egress-password'
PROXY_COPY = '/etc/remoteagents/proxy/proxy.json'
TIMER = 'ra-egress-setproxy-rollback'
ROLLBACK_SECONDS = 180
DEFAULT_URL = 'https://api.ipify.org'
MIN_LENGTH = 12
SCRYPT_N, SCRYPT_R, SCRYPT_P = 15, 8, 1   # N = 2**15


class Error(Exception):
    pass


def require(ok, message):
    if not ok:
        raise Error(message)


# ---------- пароль ----------
def hash_password(password, salt=None):
    salt = salt or os.urandom(16)
    digest = hashlib.scrypt(password.encode(), salt=salt, n=2 ** SCRYPT_N, r=SCRYPT_R, p=SCRYPT_P, maxmem=128 * 1024 * 1024, dklen=32)
    return 'scrypt$%d$%d$%d$%s$%s' % (SCRYPT_N, SCRYPT_R, SCRYPT_P, base64.b64encode(salt).decode(), base64.b64encode(digest).decode())


def check_password(password, stored):
    try:
        kind, n, r, p, salt, want = stored.strip().split('$')
        require(kind == 'scrypt', 'формат')
        got = hashlib.scrypt(password.encode(), salt=base64.b64decode(salt), n=2 ** int(n), r=int(r), p=int(p),
                             maxmem=128 * 1024 * 1024, dklen=32)
        return hmac.compare_digest(got, base64.b64decode(want))
    except (ValueError, Error):
        return False


class Ctl:
    def __init__(self, root='/', runner=None, ask=None, sleep=time.sleep):
        self.root, self.runner, self.sleep = Path(root), runner or subprocess.run, sleep
        self.ask = ask or getpass.getpass
        self.lock = _load('egress_lock')
        self.state_dir = self.path(self.lock.STATE_DIR + '/setproxy')

    def path(self, absolute):
        return self.root / str(absolute).lstrip('/')

    def run(self, args, input=None, check=True, timeout=60):
        args = [str(a) for a in args]
        try:
            result = self.runner(args, input=input, text=True, capture_output=True, timeout=timeout)
        except FileNotFoundError:
            require(not check, 'Нужная программа не установлена: ' + args[0])
            return subprocess.CompletedProcess(args, 127, '', '')
        except subprocess.TimeoutExpired:
            require(not check, 'Команда не уложилась во время: ' + args[0])
            return subprocess.CompletedProcess(args, 124, '', '')
        require(not check or result.returncode == 0, 'Команда завершилась ошибкой: %s (вывод скрыт).' % args[0])
        return result

    def write(self, absolute, text, mode=0o600, like=None):
        p = self.path(absolute)
        p.parent.mkdir(parents=True, exist_ok=True)
        tmp = p.with_name(p.name + '.tmp')
        tmp.write_text(text)
        if like is not None and like.exists():
            st = like.stat()
            os.chmod(tmp, st.st_mode & 0o777)
            if os.geteuid() == 0:
                os.chown(tmp, st.st_uid, st.st_gid)
        else:
            os.chmod(tmp, mode)
        os.replace(tmp, p)

    def write_at(self, full, text):
        full.write_text(text)
        os.chmod(full, 0o600)

    # ---------- passwd ----------
    def passwd(self):
        first = self.ask('Новый пароль смены прокси-выхода (не отображается): ')
        require(len(first) >= MIN_LENGTH, 'Пароль короче %d символов.' % MIN_LENGTH)
        require(self.ask('Повторите пароль: ') == first, 'Пароли не совпали; ничего не изменено.')
        self.write(PASSWORD_FILE, hash_password(first) + '\n', 0o600)
        return 'Пароль задан (на сервере хранится только хэш).'

    def authorize(self, password):
        p = self.path(PASSWORD_FILE)
        require(p.exists(), 'Пароль не задан: сначала выполните `ra-egress passwd`.')
        if not check_password(password, p.read_text()):
            self.sleep(1)
            raise Error('Неверный пароль; ничего не изменено.')

    # ---------- чтение состояния ----------
    def egress_conf(self):
        p = self.path(self.lock.ETC + '/egress.json')
        require(p.exists(), 'Нет записи замка (%s): выполните server-apply с ключом egress, затем повторите.' % p.name)
        return json.loads(p.read_text())

    def singbox(self):
        return json.loads(self.path(self.lock.SINGBOX).read_text())

    def exit_ip(self, url):
        res = self.run(['curl', '--disable', '--fail', '--silent', '--max-time', '15', url], check=False, timeout=30)
        return res.stdout.strip() if res.returncode == 0 else None

    def verify(self, url, expected, attempts=5):
        for i in range(attempts):
            if self.run(['systemctl', 'is-active', '--quiet', self.lock.SINGBOX_UNIT], check=False).returncode == 0 \
                    and self.run(['nft', 'list', 'table', 'inet', self.lock.TABLE], check=False).returncode == 0 \
                    and self.exit_ip(url) == expected:
                return True
            if i + 1 < attempts:
                self.sleep(2)   # sing-box ещё поднимается после перезапуска (ожидание старта, не опрос по таймеру)
        return False

    # ---------- set-proxy ----------
    def set_proxy(self, kind, server, port, exit_ip, server_ips=(), login='', proxy_password='', url=DEFAULT_URL):
        po = _load('proxy_out')
        kind, server, port = po.endpoint(kind, server, port)
        login, proxy_password = po.credentials(login, proxy_password)
        ip = ipaddress.ip_address(exit_ip)
        require(ip.version == 4 and ip.is_global, '--exit-ip: нужен публичный IPv4 нового выхода.')
        require(url.startswith('https://') and '\n' not in url, 'Нужен HTTPS URL проверки IP.')
        conf = self.egress_conf()
        new = dict(conf, exitIps=[exit_ip])
        try:
            ipaddress.ip_address(server)
            new['proxyServerIps'] = [server]
        except ValueError:
            require(server_ips, 'Адрес прокси задан именем: укажите его IP через --server-ip.')
            new['proxyServerIps'] = list(server_ips)
        try:
            self.lock.validate(new, {'server': server, 'exitIp': exit_ip})
        except self.lock.Error as exc:
            raise Error(str(exc)) from None
        before = self.singbox()
        after, _ = po.patch(before, (kind, server, port, login, proxy_password))
        require(self.state_dir.exists() is False, 'Предыдущая смена не завершена (%s); сначала `ra-egress _rollback`.' % self.state_dir)
        # кандидаты и проверки до любых изменений
        cand_sb = self.lock.singbox_text(after)
        cand_nft = self.lock.nft(new)
        sb_path, nft_path, rec_path = (self.path(p) for p in (self.lock.SINGBOX, self.lock.ETC + '/nft.conf', self.lock.ETC + '/egress.json'))
        self.state_dir.mkdir(parents=True, exist_ok=True)
        os.chmod(self.state_dir, 0o700)
        self.write_at(self.state_dir / 'candidate.json', cand_sb)
        try:
            self.run(['sing-box', 'check', '-c', self.state_dir / 'candidate.json'])
            self.write_at(self.state_dir / 'candidate.nft', cand_nft)
            self.run(['nft', '-c', '-f', self.state_dir / 'candidate.nft'])
        except Exception:
            shutil.rmtree(self.state_dir, ignore_errors=True)
            raise
        # копия для отката
        backup = {'sing-box': (sb_path, self.lock.SINGBOX), 'nft': (nft_path, self.lock.ETC + '/nft.conf'),
                  'egress': (rec_path, self.lock.ETC + '/egress.json'), 'proxy': (self.path(PROXY_COPY), PROXY_COPY)}
        manifest = {}
        for key, (src, dest) in backup.items():
            if src.exists():
                shutil.copy2(src, self.state_dir / key)
                manifest[key] = dest
        self.write_at(self.state_dir / 'manifest.json', json.dumps(manifest))
        self.run(['systemd-run', '--quiet', '--unit', TIMER, '--on-active=%ds' % ROLLBACK_SECONDS, '--timer-property=AccuracySec=1s',
                  '/usr/local/bin/ra-egress', '_rollback'])
        try:
            self.write(self.lock.SINGBOX, cand_sb, like=sb_path)
            self.write(self.lock.ETC + '/nft.conf', cand_nft, 0o644)
            self.write(self.lock.ETC + '/egress.json', json.dumps(new, indent=2, ensure_ascii=False) + '\n', 0o644)
            self.run(['nft', '-f', nft_path])                      # замок первым: новый адрес разрешён до перезапуска
            self.run(['systemctl', 'restart', self.lock.SINGBOX_UNIT])
            if not self.verify(url, exit_ip):
                raise Error('через новый прокси не получен ожидаемый IP')
            item = {k: v for k, v in (('type', kind), ('server', server), ('server_port', port),
                                      ('username', login), ('password', proxy_password)) if v != '' }
            self.write(PROXY_COPY, json.dumps(item, indent=2) + '\n', 0o600)
        except Exception as exc:
            self.rollback()
            reason = str(exc) if isinstance(exc, Error) else 'ошибка применения'
            raise Error('Откат выполнен, прежний выход восстановлен: ' + reason) from None
        self.run(['systemctl', 'stop', TIMER + '.timer'], check=False)
        self.run(['systemctl', 'reset-failed', TIMER + '.service'], check=False)
        shutil.rmtree(self.state_dir, ignore_errors=True)
        return 'Прокси-выход изменён: %s:%d, IP выхода %s. Обновите proxyOut/egress в мастер-конфиге до тех же значений.' % (server, port, exit_ip)

    def rollback(self):
        if not self.state_dir.exists():
            return 'Нечего откатывать.'
        manifest = json.loads((self.state_dir / 'manifest.json').read_text())
        for key, dest in manifest.items():
            target = self.path(dest)
            shutil.copy2(self.state_dir / key, target)
        self.run(['nft', '-f', self.path(self.lock.ETC + '/nft.conf')], check=False)
        self.run(['systemctl', 'restart', self.lock.SINGBOX_UNIT], check=False)
        self.run(['systemctl', 'stop', TIMER + '.timer'], check=False)
        shutil.rmtree(self.state_dir, ignore_errors=True)
        return 'Откат выполнен.'

    # ---------- status ----------
    def status(self, url=DEFAULT_URL, live=True):
        info = {'passwordSet': self.path(PASSWORD_FILE).exists(), 'pendingChange': self.state_dir.exists()}
        try:
            conf = self.egress_conf()
            info.update(mode=conf.get('mode'), exitIps=conf.get('exitIps'), proxyServerIps=conf.get('proxyServerIps', []))
        except (Error, ValueError):
            info['lock'] = 'нет записи замка'
        try:
            out = next((o for o in self.singbox().get('outbounds', []) if o.get('tag') == 'proxy-out'), {})
            info['proxy'] = {k: out.get(k) for k in ('type', 'server', 'server_port')}
        except (OSError, ValueError):
            info['proxy'] = None
        if live:
            info['currentIp'] = self.exit_ip(url)
        return json.dumps(info, ensure_ascii=False, indent=2)


def main(argv=None, ctl=None):
    parser = argparse.ArgumentParser(prog='ra-egress', description=__doc__.split('\n')[0])
    sub = parser.add_subparsers(dest='command', required=True)
    sub.add_parser('passwd')
    p = sub.add_parser('set-proxy')
    p.add_argument('--type', required=True, choices=['socks', 'http'])
    p.add_argument('--server', required=True)
    p.add_argument('--port', required=True, type=int)
    p.add_argument('--exit-ip', required=True)
    p.add_argument('--server-ip', action='append', default=[])
    p.add_argument('--login', default='')
    p.add_argument('--ip-check-url', default=DEFAULT_URL)
    p.add_argument('--password-stdin', action='store_true', help='1-я строка stdin — пароль ra-egress, 2-я — пароль прокси (если есть --login)')
    sub.add_parser('status').add_argument('--no-live', action='store_true')
    sub.add_parser('_rollback')
    args = parser.parse_args(argv)
    ctl = ctl or Ctl()
    try:
        if os.geteuid() != 0 and ctl.root == Path('/'):
            raise Error('Нужен root (sudo ra-egress ...).')
        if args.command == 'passwd':
            print(ctl.passwd())
        elif args.command == 'status':
            print(ctl.status(live=not args.no_live))
        elif args.command == '_rollback':
            print(ctl.rollback())
        else:
            require(ctl.path(PASSWORD_FILE).exists(), 'Пароль не задан: сначала выполните `ra-egress passwd`.')
            lines = sys.stdin.read().split('\n') if args.password_stdin else []
            password = lines[0] if args.password_stdin else ctl.ask('Пароль ra-egress (не отображается): ')
            ctl.authorize(password)
            proxy_password = ''
            if args.login:
                proxy_password = lines[1] if args.password_stdin and len(lines) > 1 else ctl.ask('Пароль прокси (не отображается): ')
            print(ctl.set_proxy(args.type, args.server, args.port, args.exit_ip, args.server_ip, args.login, proxy_password, args.ip_check_url))
    except Error as exc:
        print('Ошибка: ' + str(exc), file=sys.stderr)
        return 1
    except Exception as exc:
        print('Ошибка: %s (подробности скрыты)' % type(exc).__name__, file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
