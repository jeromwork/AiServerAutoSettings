import copy
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SERVER = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SERVER))
import server_apply as app  # noqa: E402

host = app.module('host_role')
EXAMPLE = json.loads((SERVER / 'host.example.json').read_text())
SECRETS = {'proxy-out-password-bob': 'p@ss'}


class Runner:
    def __init__(self, exit_ip='203.0.113.20'):
        self.calls, self.exit_ip, self.inputs, self.tun = [], exit_ip, [], 1

    def __call__(self, args, input=None, **kwargs):
        self.calls.append(args)
        self.inputs.append(input)
        out = ''
        if args[:3] == ['ip', 'link', 'show']:
            return subprocess.CompletedProcess(args, self.tun, '', '')
        if args[0] == 'curl' and input is None:
            out = self.exit_ip  # обычный запрос (через TUN)
        elif args[0] == 'curl':
            out = (input or '').split('\nproxy = ')[1].split('"')[1]  # адрес прокси из stdin-конфига
            out = {'socks5h://127.0.0.1:17890': self.exit_ip, 'socks5h://127.0.0.1:17891': '203.0.113.21'}.get(out, self.exit_ip if 'proxy.example.org' in out else '203.0.113.21')
        code = 0
        if args[0] == 'dpkg-query':
            out = 'install ok installed'
        if args[0] in ('incus', 'systemctl') and args[1:3] in (['is-active', '--quiet'],) :
            code = 3
        if args[:3] == ['ip', '-4', 'rule']:
            out = 'iif incusbr0 lookup 20000'
        if args[0] == 'incus' and args[2:3] == ['show']:
            code = 1
        return subprocess.CompletedProcess(args, code, out + '\n', '')


class HostRoleTests(unittest.TestCase):
    def engine(self, root, config=None, runner=None):
        system = app.System(root, runner=runner or Runner())
        return host.Engine(config or EXAMPLE, SECRETS, system), system

    def test_example_validates_and_bad_configs_are_rejected(self):
        host.validate(copy.deepcopy(EXAMPLE))
        for mutate in (lambda c: c.pop('proxyOut'),
                       lambda c: c['users'][0].update(ip='192.168.1.5'),
                       lambda c: c['users'][0].update(name='Bad Name'),
                       lambda c: c['proxyOut'].update(type='ssh'),
                       lambda c: c['bridge'].update(port=0),
                       lambda c: c.update(extra=1)):
            bad = copy.deepcopy(EXAMPLE)
            mutate(bad)
            with self.assertRaises(host.Error):
                host.validate(bad)

    def test_direct_check_with_system_tun_uses_plain_request(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner()
            runner.tun = 0
            engine, _ = self.engine(root, runner=runner)
            cfg = copy.deepcopy(EXAMPLE)
            cfg['users'] = []
            engine, _ = self.engine(root, cfg, runner)
            engine.direct_check()
            self.assertTrue(all(a[0] != 'curl' or '-K' not in a for a in runner.calls))

    def test_shared_mode_has_no_own_singbox_and_uses_base_tun(self):
        with tempfile.TemporaryDirectory() as root:
            system = app.System(root, runner=Runner())
            engine = host.Engine(copy.deepcopy(EXAMPLE), SECRETS, system, shared=True, tun='ra-tun')
            files = engine.files()
            self.assertFalse([p for p in files if 'sing-box' in p or 'singbox' in p or 'routes' in p])
            self.assertIn('iifname "incusbr0" oifname "ra-tun" accept', engine.nft())
            self.assertIn('udp dport 53 accept', engine.nft())
            self.assertNotIn('raw.dnsmasq', engine.incus_desired()[0])
            self.assertNotIn('ra-htun', json.dumps(files))

    def test_proxy_without_login_is_allowed_and_has_no_credentials(self):
        with tempfile.TemporaryDirectory() as root:
            engine, _ = self.engine(root)
            sb = engine.singbox_config()
            first = next(o for o in sb['outbounds'] if o['tag'] == 'proxy-out')
            self.assertNotIn('username', first)
            second = next(o for o in sb['outbounds'] if o['tag'] == 'user-bob')
            self.assertEqual(second['password'], 'p@ss')
            self.assertNotIn('direct', [o['type'] for o in sb['outbounds']])

    def test_nft_only_tun_and_bridge_channel_and_ipv6_dropped(self):
        with tempfile.TemporaryDirectory() as root:
            text = self.engine(root)[0].nft()
        self.assertIn('iifname "incusbr0" oifname "ra-htun" accept', text)
        self.assertIn('ip daddr 203.0.113.50 tcp dport 8443 accept', text)
        self.assertIn('iifname "incusbr0" meta nfproto ipv6 drop', text)
        self.assertIn('iifname "incusbr0" drop', text)
        self.assertNotIn('masquerade', text)
        self.assertNotIn('dport 22', text)

    def test_plan_changes_nothing(self):
        with tempfile.TemporaryDirectory() as root:
            engine, system = self.engine(root)
            result = engine.run('plan')
            self.assertEqual(system.actions, [])
            self.assertFalse(Path(root, 'etc/remoteagents').exists())
            self.assertFalse(result['ok'])

    def test_wrong_exit_ip_blocks_before_any_change(self):
        with tempfile.TemporaryDirectory() as root:
            engine, system = self.engine(root, runner=Runner(exit_ip='198.51.100.9'))
            rows = {r['part']: r for r in engine.run('apply')['parts']}
            self.assertEqual(rows['egress']['state'], 'error')
            self.assertFalse(Path(root, 'etc/remoteagents/host/sing-box.json').exists())
            self.assertEqual(system.actions, [])

    def test_apply_ok_writes_private_singbox_and_runs_incus_after_egress(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner()
            engine, system = self.engine(root, runner=runner)
            result = engine.run('apply')
            self.assertTrue(result['ok'], result['parts'])
            self.assertEqual(Path(root, 'etc/remoteagents/host/sing-box.json').stat().st_mode & 0o777, 0o600)
            names = [' '.join(c[:2]) for c in runner.calls]
            self.assertLess(names.index('systemctl restart'), names.index('incus admin'))
            self.assertEqual(engine.run('apply')['actions'][:0], [])

    def test_secrets_never_in_argv(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner()
            self.engine(root, runner=runner)[0].run('apply')
            self.assertFalse(any('p@ss' in ' '.join(map(str, c)) for c in runner.calls))

    def test_old_mode_unaffected_by_kind_dispatch(self):
        self.assertIn('host_role.py', app.CODE_FILES)
        with self.assertRaises(app.Error):
            app.validate({'kind': 'remoteagents-host', 'schema': 1})


if __name__ == '__main__':
    unittest.main()
