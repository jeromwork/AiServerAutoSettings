"""Incus как раздел `host` мастер-конфига + install.sh (подменённая система, без живых команд)."""
import copy
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

from test_host_role import Runner, EXAMPLE, SECRETS, app, host
from test_server_apply import config, VALUES

SERVER = Path(__file__).resolve().parents[1]


class Incus(Runner):
    """Состояние Incus и служб запоминается: второй прогон видит результат первого."""
    def __init__(self, containers=(), bridge=None):
        super().__init__()
        self.active, self.pool, self.profile = set(), False, False
        self.net = dict(bridge) if bridge is not None else None
        self.containers = list(containers)

    def __call__(self, args, input=None, **kwargs):
        a = [str(x) for x in args]
        if a[0] == 'systemctl':
            if a[1] == 'is-active':
                return subprocess.CompletedProcess(a, 0 if a[3] in self.active else 3, '', '')
            if a[1] in ('restart', 'start'):
                self.active.update(x for x in a[2:] if x.endswith('.service'))
            return subprocess.CompletedProcess(a, 0, '', '')
        if a[0] == 'incus':
            self.calls.append(a)
            out, code = '', 0
            if a[1:3] == ['network', 'show']:
                code = 0 if self.net is not None else 1
            elif a[1:3] == ['network', 'get']:
                out = (self.net or {}).get(a[4], '')
            elif a[1:3] == ['network', 'set']:
                self.net[a[3]] = a[4]
            elif a[1:3] == ['storage', 'show']:
                code = 0 if self.pool else 1
            elif a[1:3] == ['profile', 'show']:
                code = 0 if self.profile else 1
            elif a[1:3] == ['profile', 'create'] or a[1:3] == ['profile', 'edit']:
                self.profile = True
            elif a[1:3] == ['admin', 'init']:
                spec = json.loads(input)
                self.pool = self.pool or bool(spec['storage_pools'])
                if spec['networks']:
                    self.net = dict(spec['networks'][0]['config'])
            elif a[1] == 'version':
                code = 0
            elif a[1] == 'list':
                out = json.dumps(self.containers)
            return subprocess.CompletedProcess(a, code, out + '\n', '')
        return super().__call__(args, input=input, **kwargs)


def master():
    cfg = config()
    cfg.pop('lan'), cfg.pop('telegramGateway')
    cfg['host'] = {k: v for k, v in copy.deepcopy(EXAMPLE).items() if k in ('incus', 'limits', 'bridge', 'users')}
    cfg['proxyOut'].update(exitIp='203.0.113.20', server='proxy.example.org')
    return cfg


def box(name, ip):
    return {'name': name, 'state': {'network': {'eth0': {'addresses': [{'family': 'inet', 'address': ip}]}}}}


class HostSectionTests(unittest.TestCase):
    def run_part(self, root, runner, apply, cfg=None):
        system = app.System(root, runner=runner)
        engine = app.Engine(cfg or master(), {**VALUES, **SECRETS}, system)
        engine.rows.clear()
        ok = engine.host_part(apply)
        return engine, ok

    def test_validation_and_default_proxy(self):
        app.validate(master())
        self.assertEqual(host.from_master(master()['host'], master()['proxyOut'])['proxyOut']['server'], 'proxy.example.org')
        bad = master()
        bad['host']['users'][0]['ip'] = '192.168.1.5'
        with self.assertRaises(app.Error):
            app.validate(bad)
        bad = master()
        bad['host']['kind'] = 'x'
        with self.assertRaises(app.Error):
            app.validate(bad)

    def test_part_order_host_after_egress_lock_and_lan(self):
        text = (SERVER / 'server_apply.py').read_text()
        self.assertLess(text.index("parts.append(('egressLock'"), text.index("parts.append(('host'"))
        self.assertLess(text.index("parts.append(('host'"), text.index("('lan:' + item['name']"))

    def test_clean_server_plan_changes_nothing_then_apply_ok(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Incus()
            engine, ok = self.run_part(root, runner, False)
            self.assertFalse(ok)
            self.assertEqual(engine.s.actions, [])
            self.assertTrue(all(r['part'].startswith('host:') for r in engine.rows))
            engine, ok = self.run_part(root, runner, True)
            self.assertTrue(ok, engine.rows)
            self.assertEqual(runner.net['ipv4.address'], '10.200.0.1/24')

    def test_second_apply_does_nothing(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Incus()
            self.run_part(root, runner, True)
            engine, ok = self.run_part(root, runner, True)
            self.assertTrue(ok, engine.rows)
            self.assertEqual(engine.s.actions, [])

    def test_busy_server_foreign_container_untouched_and_ours_not_recreated(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Incus(containers=[box('stranger', '10.200.0.50'), box('alice', '10.200.0.99')],
                           bridge={'ipv4.address': '10.200.0.1/24'})
            engine, ok = self.run_part(root, runner, True)
            self.assertTrue(ok, engine.rows)
            row = next(r for r in engine.rows if r['part'] == 'host:containers')
            self.assertIn('stranger', row['summary'])
            self.assertIn('не тронуты', row['summary'])
            self.assertIn('«alice»: в конфиге 10.200.0.11, у контейнера 10.200.0.99', row['summary'])
            self.assertFalse([c for c in runner.calls if c[:3] in (['incus', 'delete'], ['incus', 'launch'], ['incus', 'init'])
                              or c[1:2] in (['delete'], ['launch'], ['stop'])])

    def test_conflicting_foreign_bridge_stops_without_changes(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Incus(bridge={'ipv4.address': '172.30.0.1/24'})
            engine, ok = self.run_part(root, runner, True)
            self.assertFalse(ok)
            self.assertEqual(engine.s.actions, [])
            self.assertEqual(runner.net['ipv4.address'], '172.30.0.1/24')
            self.assertIn('Конфликт', engine.rows[0]['summary'])
            self.assertFalse(Path(root, 'etc/remoteagents/host').exists())

    def test_foreign_bridge_and_profile_not_aligned(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Incus(bridge={'ipv4.address': '10.200.0.1/24', 'dns.mode': 'managed', 'ipv4.dhcp': 'false'})
            runner.profile = runner.pool = True
            engine, ok = self.run_part(root, runner, False)
            self.assertIn('не меняю', next(r for r in engine.rows if r['part'] == 'host:incus')['summary'])
            engine, ok = self.run_part(root, runner, True)
            self.assertTrue(ok, engine.rows)
            self.assertEqual(runner.net['dns.mode'], 'managed')
            self.assertFalse([c for c in runner.calls if c[1:3] in (['network', 'set'], ['profile', 'edit'], ['admin', 'init'])])
            self.assertIn('dns.mode', next(r for r in engine.rows if r['part'] == 'host:incus')['summary'])
            again, ok = self.run_part(root, runner, True)
            self.assertEqual(again.s.actions, [])

    def test_foreign_bridge_with_nat_stops(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Incus(bridge={'ipv4.address': '10.200.0.1/24', 'ipv4.nat': 'true'})
            runner.profile = True
            engine, ok = self.run_part(root, runner, True)
            self.assertFalse(ok)
            self.assertEqual(runner.net['ipv4.nat'], 'true')
            self.assertEqual(engine.s.actions, [])
            self.assertFalse([c for c in runner.calls if c[1:3] in (['network', 'set'], ['profile', 'edit'])])

    def test_old_kind_still_works(self):
        with tempfile.TemporaryDirectory() as root:
            result = host.Engine(EXAMPLE, SECRETS, app.System(root, runner=Incus())).run('plan')
            self.assertEqual([r['part'] for r in result['parts']][:2], ['packages', 'egress'])


class InstallScriptTests(unittest.TestCase):
    def test_syntax(self):
        self.assertEqual(subprocess.run(['bash', '-n', str(SERVER / 'install.sh')]).returncode, 0)

    def test_dry_run_plan_only_idempotent(self):
        """Локальный git-«репозиторий» со штатным server-apply.sh-заглушкой; id подменён на root."""
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            repo, bin_dir = tmp / 'repo', tmp / 'bin'
            (repo / 'server').mkdir(parents=True)
            bin_dir.mkdir()
            (repo / 'server/server-apply.sh').write_text('#!/bin/sh\necho "apply-stub $@"\n')
            (repo / 'server/server-apply.sh').chmod(0o755)
            git = ['git', '-c', 'user.email=t@t', '-c', 'user.name=t']
            subprocess.run(['git', 'init', '-q', '-b', 'main', str(repo)], check=True)
            subprocess.run([*git, '-C', str(repo), 'add', '.'], check=True)
            subprocess.run([*git, '-C', str(repo), 'commit', '-qm', 'x'], check=True)
            (tmp / 'cfg.json').write_text('{"kind": "remoteagents-config"}')
            env = {'PATH': str(bin_dir) + ':/usr/bin:/bin', 'RA_SRC': str(tmp / 'src'), 'RA_REPO': str(repo), 'HOME': str(tmp)}

            def go():
                return subprocess.run(['bash', '-c', 'id() { echo 0; }; export -f id; exec bash "$@"', '_', str(SERVER / 'install.sh'), str(tmp / 'cfg.json'), '--plan-only'],
                                      env=env, capture_output=True, text=True, stdin=subprocess.DEVNULL)
            first, second = go(), go()
            self.assertEqual(first.returncode, 0, first.stderr)
            self.assertIn('apply-stub plan --config', first.stdout)
            self.assertNotIn('apply-stub apply', first.stdout)
            self.assertEqual(second.returncode, 0, second.stderr)
            (tmp / 'src/dirty').write_text('x')
            third = go()
            self.assertNotEqual(third.returncode, 0)
            self.assertIn('локальные правки', third.stderr)


if __name__ == '__main__':
    unittest.main()
