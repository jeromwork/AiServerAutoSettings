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

lock = app.module('egress_lock')
EXAMPLE = json.loads((SERVER / 'server-apply.example.json').read_text())
EGRESS = {'mode': 'proxy-only', 'exitIps': ['104.253.198.239'], 'proxyServerIps': ['104.253.198.239'],
          'allow': [{'ip': '5.35.14.226', 'proto': 'udp', 'port': 1313, 'user': 'root'}]}
LIVE = {
    'inbounds': [{'type': 'tun', 'tag': 'tun-in', 'auto_route': True}],
    'outbounds': [{'type': 'socks', 'tag': 'proxy-out', 'server': '104.253.198.239', 'server_port': 1080},
                  {'type': 'direct', 'tag': 'direct-out'}],
    'route': {'final': 'proxy-out', 'rules': [
        {'action': 'sniff'},
        {'port': [22, 3389, 37091], 'outbound': 'direct-out'},
        {'source_port': [22, 37091], 'outbound': 'direct-out'},
        {'ip_cidr': ['109.199.96.0/20', '10.5.0.0/16'], 'outbound': 'direct-out'},
        {'ip_cidr': ['104.253.198.239/32'], 'outbound': 'direct-out'},
        {'ip_is_private': True, 'outbound': 'direct-out'}]}}


def egress(**over):
    return {**copy.deepcopy(EGRESS), **over}


class Runner:
    def __init__(self, leak=False, ip='104.253.198.239'):
        self.calls, self.leak, self.ip = [], leak, ip

    def __call__(self, args, input=None, **kwargs):
        self.calls.append(args)
        out, code = '', 0
        if args[0] == 'curl':
            out = self.ip
        if args[0] == 'runuser':
            code = 0 if self.leak else 28
        if args[:2] == ['ip', '-j']:
            out = '[{"dev": "eth0", "metric": 100}]'
        return subprocess.CompletedProcess(args, code, out + '\n', '')


class EgressLockTests(unittest.TestCase):
    def engine(self, root, cfg=None, runner=None, ssh_checked=False, live=LIVE):
        config = copy.deepcopy(EXAMPLE)
        config['egress'] = cfg or egress()
        config['egress']['proxyServerIps'] = ['104.253.198.239']
        config['proxyOut']['exitIp'] = '104.253.198.239'
        sb = Path(root, 'etc/sing-box/config.json')
        sb.parent.mkdir(parents=True)
        sb.write_text(json.dumps(live))
        sb.chmod(0o640)
        system = app.System(root, runner=runner or Runner())
        e = app.Engine(config, {}, system, ssh_checked=ssh_checked)
        e.egress_check = lambda: (True, 'ok')
        return e, system

    # ---------- конфиг ----------
    def test_validation(self):
        proxy = {'server': '104.253.198.239'}
        lock.validate(egress(), proxy)
        for bad in ({'mode': 'off'}, {'exitIps': []}, {'exitIps': ['x']}, {'extra': 1}, {'dns': ['::1']},
                    {'tunInterface': 'a b'}, {'directCidrs': ['1.2.3.4/20']}, {'directCidrs': ['109.199.96.1/32']}, {'directCidrs': ['77.91.72.183/32', '8.8.8.8/32']}, {'directCidrs': ['77.91.72.0/24']}, {'singBoxUser': 'Bad;rm'},
                    {'allow': [{'ip': '1.1.1.1', 'proto': 'icmp', 'port': 1}]}):
            with self.assertRaises(lock.Error, msg=bad):
                lock.validate(egress(**bad), proxy)
        with self.assertRaises(lock.Error):           # proxyOut.server — имя, а IP/DNS не заданы
            lock.validate({'mode': 'proxy-only', 'exitIps': ['104.253.198.239']}, {'server': 'proxy.example.org'})
        with self.assertRaises(lock.Error):           # exitIps без proxyOut.exitIp
            lock.validate(egress(), {'server': '104.253.198.239', 'exitIp': '9.9.9.9'})

    def test_master_config_validation_and_example(self):
        app.validate(copy.deepcopy(EXAMPLE))
        bad = copy.deepcopy(EXAMPLE)
        bad['egress']['mode'] = 'weird'
        with self.assertRaises(app.Error):
            app.validate(bad)
        bad = copy.deepcopy(EXAMPLE)
        del bad['proxyOut']
        with self.assertRaises(app.Error):
            app.validate(bad)
        self.assertIn('egress_lock.py', app.CODE_FILES)

    def test_without_key_nothing_changes(self):
        config = copy.deepcopy(EXAMPLE)
        del config['egress']
        e = app.Engine(config, {}, app.System('/nonexistent', runner=Runner()))
        e.run('plan')
        self.assertNotIn('egressLock', [r['part'] for r in e.rows])

    # ---------- nftables ----------
    def test_resolvers_allowed_for_any_process(self):
        text = lock.nft(egress(resolvers=['9.9.9.9']))
        self.assertIn('    ip daddr { 9.9.9.9 } udp dport 53 accept', text)
        self.assertIn('    ip daddr { 9.9.9.9 } tcp dport 53 accept', text)
        self.assertNotIn('9.9.9.9', lock.nft(egress()))

    def test_nft_enforce(self):
        text = lock.nft(egress())
        for needle in ('table inet ra_egress', 'delete table inet ra_egress', 'oifname "lo" accept', 'oifname "tun0" accept',
                       'oifname "tun-lan-*" accept', 'oifname "docker0" accept', 'oifname "incusbr0" accept',
                       'ct direction reply ct state established,related accept',
                       'socket cgroupv2 level 2 "system.slice/sing-box.service" ip daddr { 104.253.198.239 } accept',
                       'meta skuid "root" ip daddr 5.35.14.226 udp dport 1313 accept',
                       'log prefix "ra-egress-drop "', 'counter drop', 'hook forward'):
            self.assertIn(needle, text)
        # drop завершает цепочку output и не разрешает произвольный udp/tcp наружу
        out = text.split('chain forward')[0]
        self.assertTrue(out.rstrip().rstrip('}').rstrip().endswith('counter drop'))
        self.assertNotIn('dport 22', text)
        self.assertEqual(text, lock.nft(egress()))   # идемпотентно

    def test_nft_observe_has_no_drop(self):
        text = lock.nft(egress(mode='observe'))
        self.assertNotIn('drop\n', text.replace('log prefix "ra-egress-drop "', ''))
        self.assertIn('log prefix "ra-egress-drop "', text)
        self.assertIn('counter\n', text)

    def test_nft_options(self):
        text = lock.nft(egress(singBoxUser='sing-box', dns=['9.9.9.9'], directCidrs=['77.91.72.183/32'], tunInterface='ra-tun', bridges=['mybr']))
        self.assertIn('meta skuid "sing-box" ip daddr { 9.9.9.9 } udp dport 53 accept', text)
        self.assertIn('ip daddr { 77.91.72.183/32 } accept', text)
        self.assertIn('oifname "ra-tun" accept', text)
        self.assertIn('oifname "mybr" accept', text)
        self.assertNotIn('cgroupv2', text)
        self.assertNotIn('docker0', text)

    # ---------- sing-box ----------
    def test_singbox_pc_entry_loopback_override_is_kept(self):
        live = copy.deepcopy(LIVE)
        rule = {'inbound': ['vless-in'], 'auth_user': ['p-eva'], 'action': 'route', 'outbound': 'direct-out',
                'override_address': '127.0.0.1', 'override_port': 22006}
        live['route']['rules'].insert(1, dict(rule))
        new, _ = lock.patch_singbox(live, egress())
        self.assertIn(rule, new['route']['rules'])
        live['route']['rules'][1]['override_address'] = '8.8.8.8'
        with self.assertRaises(Exception):
            lock.patch_singbox(live, egress())

    def test_singbox_pc_entry_narrow_rule_and_reject_kept(self):
        live = copy.deepcopy(LIVE)
        chan = {'inbound': ['vless-in'], 'auth_user': ['p-eva'], 'ip_cidr': ['203.0.113.5/32'], 'port': [22006], 'action': 'route',
                'outbound': 'direct-out', 'override_address': '127.0.0.1', 'override_port': 22006}
        dom = dict(chan, ip_cidr=None, domain=['srv.example.org'])
        del dom['ip_cidr']
        rej1 = {'inbound': ['vless-in'], 'auth_user': ['p-eva'], 'ip_is_private': True, 'action': 'reject'}
        rej2 = {'inbound': ['vless-in'], 'auth_user': ['p-eva'], 'ip_cidr': ['203.0.113.5/32'], 'action': 'reject'}
        live['route']['rules'][1:1] = [dict(chan), dict(dom), dict(rej1), dict(rej2)]
        new, _ = lock.patch_singbox(live, egress())
        for r in (chan, dom, rej1, rej2):
            self.assertIn(r, new['route']['rules'])

    def test_singbox_patch(self):
        new, changes = lock.patch_singbox(LIVE, egress())
        rules = new['route']['rules']
        self.assertEqual(changes['ports'], [22, 3389, 37091])
        self.assertNotIn({'port': [22, 3389, 37091], 'outbound': 'direct-out'}, rules)
        self.assertTrue(all('port' not in r for r in rules))
        self.assertIn({'source_port': [22, 37091], 'outbound': 'direct-out'}, rules)     # ответы sshd остаются
        self.assertIn({'ip_cidr': ['10.5.0.0/16'], 'outbound': 'direct-out'}, rules)     # частная сеть остаётся
        self.assertFalse(any('109.199.96.0/20' in json.dumps(r) or '104.253.198.239/32' in json.dumps(r) for r in rules))
        self.assertIn({'ip_is_private': True, 'outbound': 'direct-out'}, rules)
        self.assertEqual(new['outbounds'], LIVE['outbounds'])
        self.assertEqual(lock.patch_singbox(new, egress())[0], new)                       # идемпотентно
        kept, _ = lock.patch_singbox(LIVE, egress(directCidrs=['77.91.72.183/32']))
        self.assertEqual(kept['route']['rules'][-0 - 1], {'ip_is_private': True, 'outbound': 'direct-out'})
        withdns = copy.deepcopy(LIVE)
        withdns['route']['rules'].insert(0, {'port': 53, 'action': 'hijack-dns'})
        rules = lock.patch_singbox(withdns, egress(directCidrs=['77.91.72.183/32']))[0]['route']['rules']
        i = next(n for n, r in enumerate(rules) if r.get('action') == 'hijack-dns')
        self.assertEqual(rules[i + 1], {'ip_cidr': ['77.91.72.183/32'], 'outbound': 'direct-out'})   # сразу после hijack-dns
        self.assertEqual(lock.patch_singbox(kept, egress(directCidrs=['77.91.72.183/32']))[0], kept)  # идемпотентно
        with self.assertRaises(Exception):
            lock.patch_singbox(LIVE, egress(directCidrs=['8.8.8.8/32']))
        with self.assertRaises(Exception):
            lock.nft(egress(directCidrs=['8.8.8.8/32']))

    def test_singbox_directcidrs_keep_gateway(self):
        live = copy.deepcopy(LIVE)
        live['route']['rules'].insert(1, {'ip_cidr': ['77.91.72.183/32'], 'outbound': 'direct-out'})
        new, _ = lock.patch_singbox(live, egress(directCidrs=['77.91.72.183/32']))
        self.assertIn({'ip_cidr': ['77.91.72.183/32'], 'outbound': 'direct-out'}, new['route']['rules'])

    def test_singbox_rejects_unsafe(self):
        for rule in ({'domain_suffix': ['ru'], 'outbound': 'direct-out'}, {'inbound': ['tun-in'], 'outbound': 'direct-out'},
                     {'port': [22], 'source_port': [22], 'outbound': 'direct-out'}, {'type': 'logical', 'outbound': 'direct-out'}):
            live = copy.deepcopy(LIVE)
            live['route']['rules'].append(rule)
            with self.assertRaises(lock.Error, msg=rule):
                lock.patch_singbox(live, egress())
        live = copy.deepcopy(LIVE)
        live['route']['final'] = 'direct-out'
        with self.assertRaises(lock.Error):
            lock.patch_singbox(live, egress())

    def test_networkd_heal_needrestart_and_canonical_json(self):
        u = lock.units(egress())
        self.assertIn('ExecStartPost=-+' + lock.LIB + '/ra-egress.sh heal', u[lock.NETWORKD_HEAL])
        self.assertIn('systemd-networkd', u[lock.NEEDRESTART])
        self.assertIn('heal)', lock.script(egress()))
        a, b = {'x': 1, 'a': [1, 2]}, {'a': [1, 2], 'x': 1}
        self.assertEqual(lock.egress_text(a), lock.egress_text(b))

    # ---------- сторож ----------
    def test_watchdog_units_and_state_script(self):
        u = lock.units(egress())
        dropin = u['/etc/systemd/system/sing-box.service.d/ra-egress.conf']
        for needle in ('Restart=always', 'RestartSec=3', 'StartLimitIntervalSec=0', 'ExecStopPost=-', 'ExecStartPost=-'):
            self.assertIn(needle, dropin)
        self.assertNotIn('Timer', ''.join(u.values()))      # событий достаточно, таймеров-опросов нет
        keep = u[lock.NETWORKD_KEEP]
        self.assertIn('ManageForeignRoutingPolicyRules=no', keep)
        self.assertIn('ManageForeignRoutes=no', keep)
        sh = lock.script(egress())
        self.assertIn('/run/ra-egress', sh)
        self.assertIn('rollback)', sh)
        self.assertNotIn('sleep', sh)
        subprocess.run(['bash', '-n', '/dev/stdin'], input=sh, text=True, check=True)

    # ---------- применение ----------
    def test_plan_changes_nothing(self):
        with tempfile.TemporaryDirectory() as root:
            e, system = self.engine(root)
            e.run('plan')
            row = next(r for r in e.rows if r['part'] == 'egressLock')
            self.assertEqual(row['state'], 'change')
            self.assertIn('22,3389,37091', row['summary'])
            self.assertEqual(system.actions, [])
            self.assertFalse(Path(root, 'etc/remoteagents/egress').exists())

    def test_apply_pending_then_confirm(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner()
            e, system = self.engine(root, runner=runner)
            e.install_code = lambda: False
            e.reconcile_row = lock.reconcile(e, True)
            row = e.rows[-1]
            self.assertEqual(row['state'], 'pending', row)
            self.assertTrue(Path(root, 'var/lib/remoteagents/egress-lock/pending/restore.list').exists())
            self.assertIn('table inet ra_egress {', Path(root, 'etc/remoteagents/egress/nft.conf').read_text())
            patched = json.loads(Path(root, 'etc/sing-box/config.json').read_text())
            self.assertTrue(all('port' not in r for r in patched['route']['rules']))
            self.assertEqual(Path(root, 'etc/sing-box/config.json').stat().st_mode & 0o777, 0o640)
            names = [' '.join(c[:2]) for c in runner.calls]
            self.assertLess(names.index('systemd-run --unit'), names.index('systemctl restart'))
            self.assertTrue(any(c[0] == 'systemd-run' and '--on-active=120s' in c for c in runner.calls))
            self.assertTrue(any(c[0] == 'runuser' for c in runner.calls))      # прямой выход проверяется
            # повторный apply без подтверждения ничего не делает
            e2, _ = self.engine_reuse(root, runner)
            lock.reconcile(e2, True)
            self.assertEqual(e2.rows[-1]['state'], 'pending')
            # подтверждение: таймер снимается, pending удаляется (rm — командой, здесь runner не удаляет)
            e3, _ = self.engine_reuse(root, runner, ssh_checked=True)
            lock.reconcile(e3, True)
            self.assertEqual(e3.rows[-1]['state'], 'ready')
            self.assertIn(['systemctl', 'stop', 'ra-egress-rollback.timer'], runner.calls)

    def engine_reuse(self, root, runner, ssh_checked=False):
        config = copy.deepcopy(EXAMPLE)
        config['egress'] = egress()
        config['proxyOut']['exitIp'] = '104.253.198.239'
        system = app.System(root, runner=runner)
        e = app.Engine(config, {}, system, ssh_checked=ssh_checked)
        e.egress_check = lambda: (True, 'ok')
        return e, system

    def test_leak_after_apply_rolls_back(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner(leak=True)
            e, _ = self.engine(root, runner=runner)
            e.install_code = lambda: False
            lock.reconcile(e, True)
            row = e.rows[-1]
            self.assertEqual(row['state'], 'blocked')
            self.assertIn('откат', row['summary'])
            self.assertTrue(any(c[0] == 'bash' and str(c[1]).endswith('ra-egress.sh') and c[2] == 'rollback' for c in runner.calls))

    def test_wrong_exit_ip_rolls_back(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner(ip='198.51.100.9')
            e, _ = self.engine(root, runner=runner)
            e.install_code = lambda: False
            lock.reconcile(e, True)
            self.assertEqual(e.rows[-1]['state'], 'blocked')
            self.assertIn('rollback', [c[2] for c in runner.calls if c[0] == 'bash'])

    def test_observe_mode_skips_leak_probe(self):
        with tempfile.TemporaryDirectory() as root:
            runner = Runner(leak=True)
            e, _ = self.engine(root, cfg=egress(mode='observe'), runner=runner)
            e.install_code = lambda: False
            lock.reconcile(e, True)
            self.assertEqual(e.rows[-1]['state'], 'pending')
            self.assertFalse(any(c[0] == 'runuser' for c in runner.calls))

    def test_no_exit_before_apply_blocks_install(self):
        with tempfile.TemporaryDirectory() as root:
            e, system = self.engine(root)
            e.egress_check = lambda: (False, 'нет выхода')
            with self.assertRaises(lock.Error):
                lock.reconcile(e, True)
            self.assertEqual(system.actions, [])


if __name__ == '__main__':
    unittest.main()
