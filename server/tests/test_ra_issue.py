import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from test_ra_user import FakeIncus, app, ru  # noqa: E402

SERVER = Path(__file__).resolve().parents[1]
ri = app.module('ra_issue')
PUB = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIH65/Mgb5HGi1M8ln13KGrnZaZGTc8pgi5JK+XM5sfrK'
HOSTKEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOtherServerHostKeyXXXXXXXXXXXXXXXXXXXXXXXXXXXX'
HAPPIER = 'ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-AA'


def master(**extra):
    m = {'kind': 'remoteagents-config', 'schema': 1, 'server': {'address': '203.0.113.5', 'login': 'remoteagents'},
         'proxyOut': {'type': 'http', 'server': '203.0.113.20', 'port': 6837, 'login': 'l', 'password': {'secret': 'proxy-out-password'}, 'exitIp': '203.0.113.20',
                      'checkUrl': 'https://example.org/ip'},
         'egress': {'mode': 'observe', 'exitIps': ['203.0.113.20'], 'proxyServerIps': ['203.0.113.20'], 'dns': ['1.1.1.1']},
         'servers': [{'name': 'here', 'address': '203.0.113.5', 'sshPort': 22, 'user': 'root', 'hostKey': HOSTKEY},
                     {'name': 'there', 'address': '203.0.113.9', 'sshPort': 2222, 'user': 'root', 'hostKey': HOSTKEY}],
         'issue': {'adminKey': {'secret': 'admin-ssh-key'}},
         'secrets': {'admin-ssh-key': 'ADMIN-PRIVATE-KEY', 'proxy-out-password': 'p', 'happier-access-key-ann': HAPPIER}}
    m.update(extra)
    return m


class IssueTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.fake = FakeIncus()
        self.system = app.System(self.tmp.name, runner=self.fake)
        self.dir = Path(self.tmp.name)
        self.master = self.dir / 'master.json'
        (self.dir / 'users').mkdir()
        self.write_master(master())
        pw = self.system.path('/etc/passwd')
        pw.parent.mkdir(parents=True)
        pw.write_text('remoteagents:x:1000:1000::/home/remoteagents:/bin/bash\n')
        base = self.system.path('/root/.happier/servers/cloud/daemon/connected-services/homes')
        base.mkdir(parents=True)

    def write_master(self, m):
        m['issue'] = {**m.get('issue', {}), 'usersDir': str(self.dir / 'users')}
        self.master.write_text(json.dumps(m))

    def hook(self, name='ann'):
        """Контейнер из FakeIncus не имеет sshd/host key/state: создаём как это сделал бы ra-user add."""
        box = self.fake.boxes.get(name)
        box['files']['/etc/ssh/ssh_host_ed25519_key.pub'] = HOSTKEY + ' root@x'

    def run_issue(self, args, **kw):
        out, err = io.StringIO(), io.StringIO()
        old = sys.stdout, sys.stderr
        sys.stdout, sys.stderr = out, err
        try:
            code = ri.main([*args, '--master', str(self.master), '--check-bin', '/bin/true'], system=self.system, euid=kw.pop('euid', 0), **kw)
        finally:
            sys.stdout, sys.stderr = old
        return code, out.getvalue(), err.getvalue()

    def fake_ra_user(self):
        """ra-user add нужен реальный Incus; здесь подменяем лишь Engine.run, сохраняя state как у него."""
        calls = []
        ru = ri.module('ra_user')

        def run(engine, apply):
            calls.append(engine.name)
            self.fake.boxes.setdefault(engine.name, {'profiles': ['ra-user'], 'config': {'user.ra-user': 'true'}, 'devices': {}, 'files': {}})
            self.hook(engine.name)
            st = self.system.path('%s/%s/state.json' % (ru.STATE_DIR, engine.name))
            st.parent.mkdir(parents=True, exist_ok=True)
            st.write_text(json.dumps({'ssh': {'port': 22001}, 'happier': {'secret': 'happier-access-key-' + engine.name, 'source': 'generated'}}))
            (st.parent / 'happier.key').write_text(HAPPIER)
            (st.parent / 'keys.seen').write_text(json.dumps(engine.cfg['ssh']['keys']))
            return [{'part': 'user:%s:x' % engine.name, 'state': 'ready', 'summary': 'ok'}]
        ru_run = ru.Engine.run
        ru.Engine.run = run
        self.addCleanup(setattr, ru.Engine, 'run', ru_run)
        return calls

    def test_new_person_gets_user_file_key_and_config(self):
        calls = self.fake_ra_user()
        code, out, err = self.run_issue(['ann', '--password-file', str(self.write_pw())])
        self.assertEqual(code, 0, err)
        cfg = json.loads(out)
        self.assertEqual((cfg['format'], cfg['name']), ('remoteagents-2', 'ann'))
        self.assertEqual((cfg['server']['host'], cfg['server']['port'], cfg['server']['user']), ('203.0.113.5', 22001, 'user'))
        self.assertTrue(cfg['server']['key'].startswith('enc1:') and cfg['paths']['secrets']['happier-access-key-ann'].startswith('enc1:'))
        self.assertEqual(cfg['happier']['key'], {'secret': 'happier-access-key-ann'})
        self.assertEqual(cfg['vpn']['exitIPs'], ['203.0.113.20'])
        # Диск и VS Code: серверный Диск в контейнере (папок по умолчанию нет), проброс sshd контейнера на порт ПК + запись ssh config.
        self.assertEqual(cfg['disk'], {'enabled': True, 'folders': []})
        self.assertEqual(cfg['forwards'], [{'listen': ri.SSH_LOCAL_PORT, 'to': '127.0.0.1:22'}])
        self.assertEqual(cfg['serverSsh'], {'alias': 'ra-ann', 'port': ri.SSH_LOCAL_PORT, 'user': 'user'})
        self.assertNotIn(HAPPIER, out)
        self.assertNotIn('ADMIN-PRIVATE-KEY', out + err)
        self.assertEqual(calls, ['ann'])
        uf = json.loads((self.dir / 'users/user-ann.json').read_text())
        self.assertEqual(len(uf['ssh']['keys']), 1)
        self.assertEqual((self.dir / 'users/user-ann.json').stat().st_mode & 0o777, 0o600)
        self.assertIn('ra-pc:ann', uf['ssh']['keys'][0])
        sb = ri.secretbox()
        k = sb.derive('pw', cfg['kdf'])
        self.assertEqual(json.loads(sb.decrypt(cfg['paths']['secrets']['happier-access-key-ann'], k)), HAPPIER)
        self.assertIn('PRIVATE KEY', sb.decrypt(cfg['server']['key'], k))

    def test_container_folders_from_config_xml_error_and_explicit(self):
        class R:
            def __init__(s, code, out='', err=''):
                s.returncode, s.stdout, s.stderr = code, out, err

        class Sys:
            def __init__(s, r):
                s.r, s.calls = r, []

            def run(s, args, **kw):
                s.calls.append(args)
                if isinstance(s.r, Exception):
                    raise s.r
                return s.r
        ru = ri.module('ra_user')
        xml = '<configuration><folder id="docs" label="d" path="/h"></folder><folder  path="/x" id="photo_1"/><folder id="bad id"/><defaults><folder id="" path="~"/></defaults></configuration>'
        warns = []
        self.assertEqual(ri.container_folders(Sys(R(0, xml)), 'ann', ru, warns.append), ['docs', 'photo_1'])
        self.assertEqual(len(warns), 1)
        warns.clear()
        self.assertEqual(ri.container_folders(Sys(R(1, '', 'boom')), 'ann', ru, warns.append), [])
        self.assertIn('boom', warns[0])
        self.assertEqual(ri.container_folders(Sys(OSError('x')), 'ann', ru, warns.append), [])
        self.assertEqual(len(warns), 2)

    def test_issue_fills_empty_folders_but_keeps_explicit(self):
        self.fake_ra_user()
        orig = ri.container_folders
        ri.container_folders = lambda system, name, ru, warn=None: ['f1', 'f2']
        self.addCleanup(setattr, ri, 'container_folders', orig)
        code, out, err = self.run_issue(['ann', '--password-file', str(self.write_pw())])
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)['disk']['folders'], ['f1', 'f2'])
        uf = self.dir / 'users/user-ann.json'
        u = json.loads(uf.read_text())
        u['disk'] = {'folders': ['mine']}
        uf.write_text(json.dumps(u))
        code, out, err = self.run_issue(['ann', '--password-file', str(self.write_pw())])
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)['disk']['folders'], ['mine'])

    def write_pw(self):
        p = self.dir / 'pw'
        p.write_text('pw\n')
        return p

    def test_repeat_same_container_new_key_added_old_kept_then_revoked(self):
        self.fake_ra_user()
        pw = ['--password-file', str(self.write_pw())]
        self.run_issue(['ann', *pw])
        code, out, err = self.run_issue(['ann', *pw])
        self.assertEqual(code, 0, err)
        keys = json.loads((self.dir / 'users/user-ann.json').read_text())['ssh']['keys']
        self.assertEqual(len(keys), 2)
        self.assertEqual(list(self.fake.boxes).count('ann'), 1)
        self.assertIn('ГОТОВО', err)
        self.run_issue(['ann', '--revoke-old', *pw])
        self.assertEqual(len(json.loads((self.dir / 'users/user-ann.json').read_text())['ssh']['keys']), 1)
        self.assertIn(['write', 'umask 077; mkdir -p /home/user/.ssh && cat > /home/user/.ssh/authorized_keys && chown -R user:user /home/user/.ssh'],
                      [m for m in self.fake.mutations if m[0] == 'write'])

    def test_host_lan_is_not_given_to_people_only_their_own(self):
        self.fake_ra_user()
        self.write_master(master(lan=[{'name': 'clinic', 'host': '192.168.87.188', 'port': 22, 'share': {'enabled': True, 'subnets': ['192.168.87.0/24']}}]))
        pw = ['--password-file', str(self.write_pw())]
        sb = ri.secretbox()
        code, out, err = self.run_issue(['ann', *pw])
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)['lan'], [])
        (self.dir / 'users/user-bob.json').write_text(json.dumps({'kind': 'remoteagents-user', 'schema': 1, 'name': 'bob', 'happier': {'server': 'cloud'},
            'lan': {'mode': 'server', 'hosts': [{'name': 'office', 'host': '10.5.0.10'}], 'subnets': ['10.5.0.0/16'], 'domains': ['office.example']}}))
        code, out, err = self.run_issue(['bob', *pw])
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)['lan'], [{'name': 'office', 'host': '10.5.0.10', 'port': 22,
                                                   'share': {'enabled': True, 'subnets': ['10.5.0.0/16'], 'domains': ['office.example']}}])
        self.assertNotIn('192.168.87', out)

    def test_pc_or_none_mode_gives_no_server_lan(self):
        for mode in ('pc', 'none'):
            self.assertEqual(ri.person_lan({'lan': {'mode': mode, 'hosts': [{'host': '10.5.0.10'}]}}), [])
        self.assertEqual(ri.person_lan({}), [])

    def test_user_lan_validation(self):
        ru = ri.module('ra_user')
        base = {'kind': 'remoteagents-user', 'schema': 1, 'name': 'bob'}
        for bad in ({'subnets': ['8.8.8.0/24']}, {'mode': 'x'}, {'vpn': {'secret': '../x'}}, {'hosts': [{'host': 'a b'}]}, {'extra': 1}):
            with self.assertRaises(ru.Error):
                ru.validate({**base, 'lan': bad})
        ru.validate({**base, 'lan': {'subnets': ['10.5.0.0/16'], 'vpn': {'secret': 'lan-bob'}}})

    def test_not_admin_and_bad_name_stop_before_any_change(self):
        self.fake_ra_user()
        with self.assertRaises(ri.Error):
            self.run_issue(['ann'], euid=1000)
        with self.assertRaises(ri.Error):
            self.run_issue(['Bad Name'])
        self.assertEqual(self.fake.mutations, [])
        self.assertFalse((self.dir / 'users/user-ann.json').exists())

    def test_unknown_server_in_registry(self):
        with self.assertRaises(ri.Error) as c:
            self.run_issue(['nowhere', 'ann'])
        self.assertIn('нет в реестре', str(c.exception))
        self.assertIn('there', str(c.exception))

    def test_other_server_goes_over_ssh_with_pinned_host_key_and_returns_stdout(self):
        seen = {}

        def runner(cmd, input=None, **kw):
            seen['cmd'], seen['input'] = cmd, input
            known = Path([c for c in cmd if c.startswith('UserKnownHostsFile=')][0].split('=', 1)[1]).read_text()
            seen['known'] = known
            seen['key'] = Path(cmd[cmd.index('-i') + 1]).read_text()
            return subprocess.CompletedProcess(cmd, 0, '{"format":"remoteagents-2","name":"bob"}\n', 'remote summary')
        code, out, err = self.run_issue(['there', 'bob', '--password-file', str(self.write_pw())], runner=runner)
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)['name'], 'bob')
        self.assertIn('root@203.0.113.9', seen['cmd'])
        self.assertEqual(seen['cmd'][seen['cmd'].index('-p') + 1], '2222')
        self.assertEqual(seen['cmd'][-4:], ['bob', '--password-stdin', '--out', '-'])
        self.assertEqual(seen['input'], 'pw\n')
        self.assertIn('[203.0.113.9]:2222 ' + HOSTKEY, seen['known'])
        self.assertIn('ADMIN-PRIVATE-KEY', seen['key'])
        self.assertNotIn('ADMIN-PRIVATE-KEY', ' '.join(seen['cmd']) + out + err)
        self.assertFalse(Path(seen['cmd'][seen['cmd'].index('-i') + 1]).exists())  # ключ админа удалён после вызова
        self.assertEqual(self.fake.mutations, [])  # локально ничего не создавалось

    def test_remote_failure_masks_admin_key(self):
        def runner(cmd, **kw):
            return subprocess.CompletedProcess(cmd, 255, '', 'Permission denied ADMIN-PRIVATE-KEY')
        with self.assertRaises(ri.Error) as c:
            self.run_issue(['there', 'bob'], runner=runner)
        self.assertNotIn('ADMIN-PRIVATE-KEY', str(c.exception))

    def test_own_name_in_registry_is_local(self):
        self.fake_ra_user()
        code, out, err = self.run_issue(['here', 'ann'])
        self.assertEqual(code, 0, err)
        self.assertIn('ann', self.fake.boxes)

    def test_registry_validation(self):
        for bad in ({'servers': [{'name': 'x', 'address': 'a', 'hostKey': 'nope'}]},
                    {'servers': [{'name': 'x', 'address': 'a', 'hostKey': HOSTKEY, 'extra': 1}]},
                    {'issue': {'adminKey': 'inline-secret'}},
                    {'issue': {'self': 'ghost'}}):
            with self.assertRaises(ri.Error):
                ri.validate_master({**master(), **bad})
        ri.validate_master(master())

    def test_server_apply_accepts_registry(self):
        app.validate(json.loads(json.dumps(master())))


    def test_entries_give_person_own_uuid_and_isolating_rule(self):
        self.fake_ra_user()
        sb = {'inbounds': [{'type': 'tun', 'tag': 'system-tun'},
                           {'type': 'vless', 'tag': 'vless-in', 'listen': '::', 'listen_port': 443, 'users': [{'name': 'admin', 'uuid': 'A'}],
                            'tls': {'enabled': True, 'server_name': 'h.example', 'certificate': ['-----BEGIN CERTIFICATE-----', 'X']}},
                           {'type': 'vless', 'tag': 'ws-in', 'listen': '::', 'listen_port': 2053, 'users': [],
                            'tls': {'enabled': True, 'server_name': 'h.example', 'certificate': ['C']}, 'transport': {'type': 'ws', 'path': '/p'}}],
              'route': {'final': 'proxy-out', 'rules': [{'ip_is_private': True, 'outbound': 'direct-out'}]}}
        f = self.system.path('/etc/sing-box/config.json')
        f.parent.mkdir(parents=True)
        f.write_text(json.dumps(sb))
        m = master()
        m['issue']['entries'] = [{'inbound': 'vless-in', 'kind': 'vless'}, {'inbound': 'ws-in', 'kind': 'ws', 'name': 'sslip'}]
        self.write_master(m)
        ru_run = self.system.run
        self.system.run = lambda args, **kw: (subprocess.CompletedProcess(args, 0, '', '') if args[0] in ('sing-box', 'systemctl') else ru_run(args, **kw))
        self.system.active = lambda unit: True
        pw = ['--password-file', str(self.write_pw())]
        code, out, err = self.run_issue(['ann', *pw])
        self.assertEqual(code, 0, err)
        cfg = json.loads(out)
        sbk = ri.secretbox()
        k = sbk.derive('pw', cfg['kdf'])
        chan = json.loads(sbk.decrypt(cfg['paths']['channel'], k))
        live = json.loads(f.read_text())
        users = {u['name']: u['uuid'] for i in live['inbounds'] if i.get('tag') in ('vless-in', 'ws-in') for u in i['users']}
        self.assertEqual(users['p-ann'], chan['outbounds'][0]['uuid'])
        self.assertEqual(users['admin'], 'A')
        rule = live['route']['rules'][0]
        self.assertEqual((rule['auth_user'], rule['override_address'], rule['override_port']), (['p-ann'], '127.0.0.1', 22001))
        self.assertEqual((rule['ip_cidr'], rule['port']), (['203.0.113.5/32'], [22001]))
        rr = live['route']['rules']
        rej = [i for i, r in enumerate(rr) if r.get('action') == 'reject']
        self.assertEqual(len(rej), 2)
        self.assertTrue(rr[rej[0]]['ip_is_private'] and rr[rej[1]]['ip_cidr'] == ['203.0.113.5/32'])
        self.assertLess(max(rej), len(rr) - 1)  # раньше общего ip_is_private
        self.assertEqual(rr[rej[0]]['auth_user'], ['p-ann'])
        self.assertEqual(live['route']['rules'][-1], {'ip_is_private': True, 'outbound': 'direct-out'})
        self.assertEqual((cfg['paths']['wsEntries'][0]['name'], cfg['paths']['wsEntries'][0]['path']), ('sslip', '/p'))
        self.assertNotIn('direct', [r.get('name') for r in cfg['paths'].get('relays', [])])  # relay = VLESS-узел, не прямой SSH
        self.assertIn('UUID создан', err)
        before = f.read_text()
        code, out, err = self.run_issue(['ann', *pw])
        self.assertEqual(f.read_text(), before)
        self.assertIn('без изменений', err)
        self.run_issue(['ann', '--revoke-old', *pw])
        self.assertNotEqual(f.read_text(), before)
        self.system.run = ru_run

    def entries_setup(self):
        self.fake_ra_user()
        sb = {'inbounds': [{'type': 'vless', 'tag': 'vless-in', 'listen': '::', 'listen_port': 443, 'users': [{'name': 'admin', 'uuid': 'A'}],
                            'tls': {'enabled': True, 'server_name': 'h.example', 'certificate': ['X']}}],
              'route': {'final': 'proxy-out', 'rules': [{'ip_is_private': True, 'outbound': 'direct-out'}]}}
        f = self.system.path('/etc/sing-box/config.json')
        f.parent.mkdir(parents=True)
        f.write_text(json.dumps(sb))
        m = master()
        m['issue']['entries'] = [{'inbound': 'vless-in', 'kind': 'vless'}]
        self.write_master(m)
        self.calls = []
        ru_run = self.system.run

        def run(args, **kw):
            if args[0] in ('sing-box', 'systemctl'):
                self.calls.append(list(args))
                bad = args[0] == 'sing-box' and getattr(self, 'bad_check', False)
                if bad and kw.get('check', True):
                    raise app.Error('Команда завершилась ошибкой; диагностический вывод скрыт.')
                return subprocess.CompletedProcess(args, 1 if bad else 0, '', '')
            return ru_run(args, **kw)
        self.system.run = run
        self.system.active = lambda unit: True
        return f

    def test_dry_run_changes_nothing(self):
        import hashlib
        f = self.entries_setup()
        h = lambda: hashlib.sha256(f.read_bytes()).hexdigest()
        before, names = h(), sorted(p.name for p in f.parent.iterdir())
        code, out, err = self.run_issue(['ann', '--dry-run'])
        self.assertEqual(code, 0, err)
        self.assertIn('DRY-RUN', out)
        self.assertIn('p-ann', out)
        self.assertEqual(h(), before)
        self.assertEqual(sorted(p.name for p in f.parent.iterdir()), names)  # ни копии, ни кандидата
        self.assertEqual(self.calls, [])  # ни check, ни reload
        self.assertFalse(self.system.path('/etc/remoteagents/people-entries.json').exists())
        self.assertFalse((self.dir / 'users' / 'ann.json').exists())

    def test_real_write_makes_backup_and_repeat_does_nothing(self):
        f = self.entries_setup()
        before = f.read_bytes()
        pw = ['--password-file', str(self.write_pw())]
        code, out, err = self.run_issue(['ann', *pw])
        self.assertEqual(code, 0, err)
        backups = [p for p in f.parent.iterdir() if '.ra-issue-' in p.name]
        self.assertEqual(len(backups), 1)
        self.assertEqual(backups[0].read_bytes(), before)
        self.assertEqual(backups[0].stat().st_mode & 0o777, 0o600)
        self.assertIn('Откат: cp -p', err)
        self.assertIn(['systemctl', 'reload-or-restart', 'sing-box'], self.calls)
        self.calls.clear()
        after = f.read_bytes()
        code, out, err = self.run_issue(['ann', *pw])
        self.assertEqual((f.read_bytes(), self.calls), (after, []))  # повтор: файл цел, без check и reload
        self.assertEqual(len([p for p in f.parent.iterdir() if '.ra-issue-' in p.name]), 1)
        code, out, err = self.run_issue(['ann', '--dry-run'])
        self.assertIn('без изменений', out)

    def test_bad_check_leaves_live_config_intact(self):
        f = self.entries_setup()
        before = f.read_bytes()
        self.bad_check = True
        with self.assertRaises(app.Error):
            self.run_issue(['ann', '--password-file', str(self.write_pw())])
        self.assertEqual(f.read_bytes(), before)
        self.assertEqual([c for c in self.calls if c[0] == 'systemctl'], [])
        self.assertEqual([p for p in f.parent.iterdir() if '.ra-issue-' in p.name], [])

    def test_missing_check_binary_stops(self):
        self.fake_ra_user()
        with self.assertRaises(ri.Error):
            ri.check_config('{}', 'pw', '/nonexistent/remoteagents')

    def test_recovery_snapshot_keeps_people(self):
        pe = ri.module('people_entries')
        text = pe.dump({'inbounds': [{'tag': 'vless-in', 'type': 'vless'}], 'route': {'rules': []}})
        self.assertEqual(pe.render(text, {'inbounds': [], 'people': {}}), text)
        out = json.loads(pe.render(text, {'inbounds': ['vless-in'], 'people': {'ann': {'uuid': 'U', 'port': 22001}}}))
        self.assertEqual(out['inbounds'][0]['users'], [{'name': 'p-ann', 'uuid': 'U'}])
        self.assertEqual(out['route']['rules'][0]['override_port'], 22001)

    def test_people_rules_narrow_and_isolate(self):
        pe = ri.module('people_entries')
        reg = {'inbounds': ['vless-in'], 'host': 'srv.example.org', 'people': {'a': {'uuid': 'U', 'port': 22001}, 'b': {'uuid': 'V', 'port': 22002}}}
        r = pe.rules(reg)
        self.assertEqual([(x['auth_user'], x.get('domain'), x.get('port')) for x in r[:2]],
                         [(['p-a'], ['srv.example.org'], [22001]), (['p-b'], ['srv.example.org'], [22002])])
        self.assertEqual([x['action'] for x in r[2:]], ['reject', 'reject'])
        self.assertEqual(r[2]['auth_user'], ['p-a', 'p-b'])
        del reg['host']  # старый реестр: прежнее правило, без reject
        old = pe.rules(reg)
        self.assertEqual(len(old), 2)
        self.assertNotIn('ip_cidr', old[0])


if __name__ == '__main__':
    unittest.main()
