"""ra-egress (Linux-only: root, nft, systemd). Всё в временном корне с подменой команд."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SERVER = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SERVER))
import ra_egress as ra  # noqa: E402
import server_apply as app  # noqa: E402

lock = app.module('egress_lock')
OLD, NEW = '104.253.198.239', '45.33.32.156'
EGRESS = {'mode': 'proxy-only', 'exitIps': [OLD], 'proxyServerIps': [OLD]}
SB = {'inbounds': [{'type': 'tun', 'tag': 'tun-in', 'auto_route': True}],
      'outbounds': [{'type': 'socks', 'tag': 'proxy-out', 'server': OLD, 'server_port': 1080}, {'type': 'direct', 'tag': 'direct-out'}],
      'route': {'final': 'proxy-out', 'rules': [{'ip_is_private': True, 'outbound': 'direct-out'}]}}


class Runner:
    def __init__(self, ip=NEW, check_ok=True):
        self.calls, self.ip, self.check_ok = [], ip, check_ok

    def __call__(self, args, input=None, **kwargs):
        self.calls.append(args)
        code = 1 if args[:2] == ['sing-box', 'check'] and not self.check_ok else 0
        return subprocess.CompletedProcess(args, code, self.ip + '\n' if args[0] == 'curl' else '', '')


class Case(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = tmp.name
        for path, text in ((lock.SINGBOX, json.dumps(SB)), (lock.ETC + '/egress.json', json.dumps(EGRESS)), (lock.ETC + '/nft.conf', lock.nft(EGRESS))):
            p = Path(self.root, path.lstrip('/'))
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(text)

    def ctl(self, runner=None, answers=()):
        answers = list(answers)
        return ra.Ctl(self.root, runner or Runner(), ask=lambda prompt: answers.pop(0), sleep=lambda s: None)

    def read(self, path):
        return Path(self.root, path.lstrip('/')).read_text()

    def proxy(self):
        return next(o for o in json.loads(self.read(lock.SINGBOX))['outbounds'] if o['tag'] == 'proxy-out')

    def set_proxy(self, c):
        return c.set_proxy('socks', NEW, 1081, NEW)


class PasswordTests(Case):
    def test_passwd_stores_only_hash_with_0600(self):
        c = self.ctl(answers=['correct horse battery', 'correct horse battery'])
        c.passwd()
        p = Path(self.root, ra.PASSWORD_FILE.lstrip('/'))
        self.assertEqual(p.stat().st_mode & 0o777, 0o600)
        self.assertNotIn('correct horse', p.read_text())
        self.assertTrue(p.read_text().startswith('scrypt$'))
        c.authorize('correct horse battery')
        with self.assertRaises(ra.Error):
            c.authorize('wrong password!!')

    def test_passwd_rejects_mismatch_and_short(self):
        with self.assertRaises(ra.Error):
            self.ctl(answers=['correct horse battery', 'other other other']).passwd()
        with self.assertRaises(ra.Error):
            self.ctl(answers=['short', 'short']).passwd()
        self.assertFalse(Path(self.root, ra.PASSWORD_FILE.lstrip('/')).exists())

    def test_set_proxy_refused_without_password(self):
        runner = Runner()
        code = ra.main(['set-proxy', '--type', 'socks', '--server', NEW, '--port', '1081', '--exit-ip', NEW], ctl=self.ctl(runner))
        self.assertEqual(code, 1)
        self.assertEqual(self.proxy()['server'], OLD)
        self.assertEqual(runner.calls, [])

    def test_set_proxy_wrong_password_changes_nothing(self):
        self.ctl(answers=['correct horse battery'] * 2).passwd()
        runner = Runner()
        c = self.ctl(runner, answers=['bad password!!'])
        self.assertEqual(ra.main(['set-proxy', '--type', 'socks', '--server', NEW, '--port', '1081', '--exit-ip', NEW], ctl=c), 1)
        self.assertEqual(self.proxy()['server'], OLD)
        self.assertEqual(runner.calls, [])


class SetProxyTests(Case):
    def test_set_proxy_applies_proxy_and_lock(self):
        runner = Runner()
        out = self.set_proxy(self.ctl(runner))
        self.assertIn(NEW, out)
        self.assertEqual((self.proxy()['server'], self.proxy()['server_port']), (NEW, 1081))
        self.assertIn(NEW, self.read(lock.ETC + '/nft.conf'))
        self.assertNotIn(OLD, self.read(lock.ETC + '/nft.conf'))
        self.assertEqual(json.loads(self.read(lock.ETC + '/egress.json'))['exitIps'], [NEW])
        names = [c[0] + ' ' + c[1] for c in runner.calls if len(c) > 1]
        self.assertLess(names.index('sing-box check'), names.index('systemd-run --quiet'))
        self.assertLess(names.index('systemd-run --quiet'), names.index('systemctl restart'))
        self.assertIn(['systemctl', 'stop', ra.TIMER + '.timer'], runner.calls)
        self.assertFalse(self.ctl().state_dir.exists())

    def test_bad_singbox_check_changes_nothing(self):
        before = (self.read(lock.SINGBOX), self.read(lock.ETC + '/nft.conf'))
        runner = Runner(check_ok=False)
        with self.assertRaises(ra.Error):
            self.set_proxy(self.ctl(runner))
        self.assertEqual((self.read(lock.SINGBOX), self.read(lock.ETC + '/nft.conf')), before)
        self.assertFalse(self.ctl().state_dir.exists())
        self.assertFalse(any(c[0] in ('systemd-run',) or c[:2] == ['systemctl', 'restart'] for c in runner.calls))

    def test_wrong_exit_ip_rolls_back_everything(self):
        before = (self.read(lock.SINGBOX), self.read(lock.ETC + '/nft.conf'), self.read(lock.ETC + '/egress.json'))
        runner = Runner(ip='93.184.216.34')   # выход не тот, что заявлен
        with self.assertRaises(ra.Error) as cm:
            self.set_proxy(self.ctl(runner))
        self.assertIn('Откат', str(cm.exception))
        self.assertEqual((self.read(lock.SINGBOX), self.read(lock.ETC + '/nft.conf'), self.read(lock.ETC + '/egress.json')), before)
        self.assertGreaterEqual(sum(c[:2] == ['systemctl', 'restart'] for c in runner.calls), 2)   # рестарт и рестарт после отката
        self.assertFalse(self.ctl().state_dir.exists())

    def test_status_has_no_secrets(self):
        c = self.ctl()
        data = json.loads(c.status())
        self.assertEqual(data['exitIps'], [OLD])
        self.assertFalse(data['passwordSet'])
        self.assertNotIn('password', json.dumps(data).replace('passwordSet', ''))


class MasterConfigGuardTests(Case):
    def test_installed_exits_parsed(self):
        self.assertEqual(lock.installed_exits(lock.nft(EGRESS)), [OLD])
        self.assertIsNone(lock.installed_exits('table inet x {}'))

    def test_apply_refuses_changed_exit_on_configured_server(self):
        e = app.Engine({'egress': dict(EGRESS, exitIps=[NEW], proxyServerIps=[NEW]), 'proxyOut': {'server': NEW, 'exitIp': NEW}}, {},
                       app.System(self.root, runner=Runner()))
        with self.assertRaises(lock.Error) as cm:
            lock.reconcile(e, False)
        self.assertIn('ra-egress set-proxy', str(cm.exception))

    def test_apply_same_exit_passes_guard(self):
        e = app.Engine({'egress': dict(EGRESS), 'proxyOut': {'server': OLD, 'exitIp': OLD}}, {}, app.System(self.root, runner=Runner()))
        try:
            lock.reconcile(e, False)
        except lock.Error as exc:
            self.assertNotIn('ra-egress', str(exc))

    def test_files_record_egress_json(self):
        self.assertIn(lock.ETC + '/egress.json', lock.files(EGRESS, '{}'))


if __name__ == '__main__':
    unittest.main()
