import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

SERVER = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SERVER))
import server_apply as app  # noqa: E402

ru = app.module('ra_user')
USER = json.loads((SERVER / 'user.example.json').read_text())
ACCOUNTS = [
    {'id': 'acc1', 'service': 'claude', 'label': 'acc1 — 20$', 'assignedTo': ['eva']},
    {'id': 'acc2', 'service': 'claude', 'label': 'acc2 — 100$', 'assignedTo': ['eva', 'ivan']},
    {'id': 'main', 'service': 'gemini', 'label': 'Gemini', 'assignedTo': ['ivan']},
    {'id': 'adm', 'service': 'codex', 'label': 'Admin only'},
    {'id': 'main', 'service': 'codex', 'label': 'Codex', 'assignedTo': ['eva']},
]
SECRETS = {'happier-access-key-eva': 'KEY-EVA', 'happier-access-key-ivan': 'KEY-IVAN'}
HOST = {'limits': {'cpu': 1, 'memory': '1GiB', 'disk': '10GiB'}, 'users': [{'name': 'eva', 'ip': '10.200.0.11'}]}


class FakeIncus:
    def __init__(self):
        self.image = True
        self.boxes = {'foreign': {'profiles': ['default'], 'config': {}, 'devices': {}, 'files': {}}}
        self.mutations, self.inputs = [], []

    def __call__(self, args, input=None, **kw):
        out, code = '', 0
        a = list(args)[1:]
        if a[:2] == ['image', 'info']:
            code = 0 if self.image else 1
        elif a[0] == 'list':
            out = json.dumps([{'name': n, 'status': 'Running', 'profiles': b['profiles'], 'config': b['config'], 'devices': b['devices'],
                               'expanded_devices': b.get('expanded', {})}
                              for n, b in self.boxes.items() if len(a) < 2 or a[1] == '--format' or a[1] == n])
        elif a[0] == 'init':
            self.mutations.append(a)
            self.boxes[a[2]] = {'profiles': [a[4]], 'config': {}, 'devices': {}, 'files': {}}
        elif a[0] == 'config' and a[1] == 'set':
            self.mutations.append(a)
            self.boxes[a[2]]['config'][a[3]] = a[4]
        elif a[:3] == ['config', 'device', 'override']:
            self.mutations.append(a)
            self.boxes[a[3]].setdefault('expanded', {}).setdefault(a[4], {'type': 'nic'}).update(dict(kv.split('=', 1) for kv in a[5:] if '=' in kv))
        elif a[:3] == ['config', 'device', 'add']:
            self.mutations.append(a)
            self.boxes[a[3]]['devices'][a[4]] = dict(kv.split('=', 1) for kv in a[6:])
        elif a[:3] == ['config', 'device', 'set']:
            self.mutations.append(a)
            self.boxes[a[3]]['devices'][a[4]].update(dict(kv.split('=', 1) for kv in a[5:]))
        elif a[:3] == ['config', 'device', 'remove']:
            self.mutations.append(a)
            del self.boxes[a[3]]['devices'][a[4]]
        elif a[0] == 'start':
            self.mutations.append(a)
        elif a[0] == 'exec':
            box = self.boxes[a[1]]
            if a[3] == 'sh':
                script = a[5]
                m, handled = None, True
                if script.startswith('dpkg -s libatomic1'):
                    code = 0 if box['files'].get('/libatomic1') else 1
                elif script.startswith('DEBIAN_FRONTEND=noninteractive apt-get update'):
                    self.mutations.append(['apt-libatomic'])
                    box['files']['/libatomic1'] = '1'
                elif script.startswith('umask 077; d='):
                    box['files'][re.search(r'd=(\S+?)/granted/(\S+?);.*cat > \$d/(\S+?) &&', script).expand(r'\1/granted/\2/\3')] = input
                    self.mutations.append(['grant-copy'])
                elif ' install provider ' in script:
                    self.mutations.append(['provider', script.rsplit(' ', 1)[1]])
                elif script.startswith('runuser') and script.endswith('ra-lab --help >/dev/null'):
                    self.mutations.append(['ralab-smoke', script])
                elif script.startswith('rm -'):
                    self.mutations.append(['rm', script])
                    box['files'].pop(script.split()[-1], None)
                else:
                    handled = False
                    m = re.match(r'test -[sfe] (\S+)$', script)
                if handled:
                    pass
                elif m:
                    code = 0 if m.group(1) in box['files'] else 1
                elif script.startswith('command -v openvpn'):
                    code = 0 if '/bin/openvpn' in box['files'] else 1
                elif script.startswith('DEBIAN_FRONTEND'):
                    self.mutations.append(['apt', script])
                    box['files']['/bin/openvpn'] = '1'
                elif script.startswith('install -d') and 'cat >' not in script:
                    self.mutations.append(['disk-dirs', script])
                    box['files']['/disk/dir'] = '1'
                elif script.startswith('test -x'):
                    code = 0 if all(k in box['files'] for k in ('/home/user/.local/share/remote-disk/bin/syncthing',
                                                                 '/home/user/.local/share/remote-disk/ports.json', '/disk/dir')) else 1
                elif script.startswith('runuser') and 'XDG_RUNTIME_DIR' in script:
                    if 'is-active' in script:
                        code = 0 if box['files'].get('/active/disk') else 1
                    else:
                        self.mutations.append(['disk', script])
                        if 'server-disk.sh bootstrap' in script:
                            box['files']['/home/user/.local/share/remote-disk/bin/syncthing'] = 'bin'
                            box['files']['/home/user/.local/share/remote-disk/ports.json'] = '{}'
                        if 'enable --now remoteagents-syncthing' in script:
                            box['files']['/active/disk'] = '1'
                elif script.startswith('systemctl is-active --quiet ra-lan'):
                    code = 0 if box['files'].get('/active/lan') else 1
                elif script.startswith('systemctl disable --now ra-lan'):
                    self.mutations.append(['sys', script])
                    box['files'].pop('/active/lan', None)
                    box['files'].pop('/etc/systemd/system/ra-lan.service', None)
                elif script.startswith('systemctl enable --now ra-lan'):
                    self.mutations.append(['sys', script])
                    box['files']['/active/lan'] = '1'
                elif script.startswith('systemctl is-active'):
                    code = 0 if 'ssh' in script and box.get('ssh_active', True) or box['files'].get('/active/web') else 1
                elif script.startswith(('systemctl', 'curl', 'chown')):
                    self.mutations.append(['sys', script])
                    if 'enable --now ra-happier-web' in script:
                        box['files']['/active/web'] = '1'
                elif script.startswith('runuser') and script.endswith('installed'):
                    code = 0 if '/installed' in box['files'] else 1
                elif script.startswith('runuser') and script.endswith('update'):
                    self.mutations.append(['update', script])
                    box['files']['/installed'] = '1'
                elif script.startswith('cat ') and '>' not in script:
                    path = script[4:]
                    code, out = (0, box['files'][path]) if path in box['files'] else (1, '')
                else:
                    self.mutations.append(['write', script])
                    self.inputs.append(input)
                    box['files'][re.search(r'cat > (\S+)', script).group(1)] = input
            elif a[3:5] == ['runuser', '-u'] and 'node' in a and '-e' in a:  # облако Happier человека: list / delete
                action, svc, pid = a[-3:]
                cloud = box.setdefault('cloud', {})
                if action == 'delete':
                    self.mutations.append(['cloud-delete', svc, pid])
                    lst = cloud.get(svc, [])
                    if pid in lst:
                        lst.remove(pid)
                    out = '{}'
                else:
                    out = json.dumps({'profiles': [{'profileId': p} for p in cloud.get(svc, [])]})
            elif a[3:5] == ['runuser', '-u'] and 'python3' in a and '-c' in a:  # happier connect --import
                self.mutations.append(['connect'] + a[-8:])
                self.inputs.append(input)
                svc = {'codex': 'openai-codex', 'agy': 'antigravity'}[a[a.index('connect') + 1]]
                lst = box.setdefault('cloud', {}).setdefault(svc, [])
                if a[a.index('--profile') + 1] not in lst:
                    lst.append(a[a.index('--profile') + 1])
            elif a[3:5] == ['runuser', '-u'] and a[-3:-1] == ['install', 'provider']:
                self.mutations.append(['provider', a[-1]])
            elif a[3:5] == ['runuser', '-u']:
                self.mutations.append(a[3:])
                self.inputs.append(input)
                box['files'][a[-1]] = 'x'
                if a[-1].endswith('user_account.mjs'):
                    box['files']['/home/user/.happier/servers/cloud/access.key'] = 'logged-in'
            elif a[3] == 'cat':
                code, out = (0, box['files'][a[4]]) if a[4] in box['files'] else (1, '')
        elif a[0] in ('snapshot', 'publish', 'delete'):
            self.mutations.append(a)
            if a[0] == 'delete':
                del self.boxes[a[2]]
        return subprocess.CompletedProcess(args, code, out, '')


class RaUserTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.fake = FakeIncus()
        self.system = app.System(self.tmp.name, runner=self.fake)
        self.home = Path('/home/admin')
        base = self.system.path(self.home / '.happier/servers/cloud/daemon/connected-services/homes')
        for svc, ident in (('claude-subscription', 'acc1'), ('claude-subscription', 'acc2')):
            (base / svc / ident).mkdir(parents=True)
        agy = base / 'antigravity/main/agy/antigravity-cli'
        agy.mkdir(parents=True)
        (agy / 'antigravity-oauth-token').write_text(json.dumps({'auth_method': 'consumer', 'token': {'access_token': 'AT-G', 'refresh_token': 'RT-G'}}))
        codex = base / 'openai-codex/main/codex/codex-home'
        codex.mkdir(parents=True)
        (codex / 'auth.json').write_text(json.dumps({'refresh_token': 'RT-C-SECRET', 'tokens': {'access_token': 'AT-C', 'refresh_token': 'RT-C-SECRET', 'account_id': 'acc'}}))

    def user(self, name='eva', **extra):
        cfg = json.loads(json.dumps(USER))
        cfg['name'] = name
        cfg['happier']['accessKey']['secret'] = 'happier-access-key-' + name
        cfg.update(extra)
        return cfg

    def run_user(self, cfg=None, apply=True, accounts=ACCOUNTS):
        engine = ru.Engine(cfg or self.user(), self.system, accounts, self.home, SECRETS, HOST)
        return engine.run(apply)

    def states(self, rows):
        return {r['part'].split(':', 2)[2]: r['state'] for r in rows}

    def test_validation(self):
        ru.validate(self.user())
        for bad in ({'name': 'Bad Name'}, {'extra': 1}, {'projects': [{'git': '-x', 'path': 'a'}]}, {'projects': [{'git': 'https://h/x.git', 'path': '../a'}]},
                    {'happier': {'accessKey': {'secret': 'A B'}}}, {'resources': {'cpu': 0}}):
            with self.assertRaises(ru.Error):
                ru.validate({**self.user(), **bad})

    PROFILE = ('client\ndev tun\nproto udp\nremote vpn.example.org 1194\nroute 10.5.0.0 255.255.0.0\nredirect-gateway def1\nup /tmp/evil.sh\n'
               '<ca>\nCA-DATA\n</ca>\n<key>\nSECRET-KEY-DATA\n</key>\n').replace('up /tmp/evil.sh\n', '')

    def lan_user(self, **lan):
        return self.user(lan={'mode': 'server', 'hosts': [{'host': '10.5.0.10'}], 'subnets': ['10.6.0.0/24'], 'vpn': {'secret': 'lan-eva'}, **lan})

    def run_lan(self, cfg, secrets, apply=True):
        return ru.Engine(cfg, self.system, ACCOUNTS, self.home, secrets, HOST).run(apply)

    def test_no_lan_nothing_installed_or_started(self):
        rows = self.run_user()
        self.assertEqual(self.states(rows)['lan'], 'ready')
        self.assertFalse([m for m in self.fake.mutations if 'ra-lan' in json.dumps(m) or m[0] == 'apt'])

    def test_lan_vpn_generated_inside_container_without_host_hooks(self):
        sec = {**SECRETS, 'lan-eva': self.PROFILE}
        rows = self.run_lan(self.lan_user(), sec)
        self.assertEqual(self.states(rows)['lan'], 'ready')
        files = self.fake.boxes['eva']['files']
        conf = files['/etc/ra-lan/client.conf']
        self.assertIn('route-noexec', conf)
        self.assertIn('route-up "/etc/ra-lan/route-up.sh"', conf)
        self.assertNotIn('/usr/local/lib/remoteagents', conf)
        self.assertNotIn('redirect-gateway def1', conf.replace('pull-filter ignore "redirect-gateway"', ''))
        self.assertIn('SECRET-KEY-DATA', conf)
        self.assertEqual(files['/etc/ra-lan/route-up.sh'], '#!/bin/sh\nip route replace 10.5.0.0/16 dev "$dev"\nip route replace 10.6.0.0/24 dev "$dev"\n')
        self.assertIn('ExecStart=/usr/sbin/openvpn --config /etc/ra-lan/client.conf', files['/etc/systemd/system/ra-lan.service'])
        self.assertIn(['write', 'umask 022; mkdir -p /etc/ra-lan && cat > /etc/ra-lan/client.conf && chmod 600 /etc/ra-lan/client.conf'],
                      [m for m in self.fake.mutations if m[0] == 'write'])
        self.assertNotIn('SECRET-KEY-DATA', json.dumps(rows) + json.dumps([m for m in self.fake.mutations]))
        self.assertTrue(any(m[0] == 'apt' for m in self.fake.mutations))

    def test_lan_repeat_changes_nothing_and_removal_stops_it(self):
        sec = {**SECRETS, 'lan-eva': self.PROFILE}
        self.run_lan(self.lan_user(), sec)
        before = len(self.fake.mutations)
        rows = self.run_lan(self.lan_user(), sec)
        self.assertEqual(self.states(rows)['lan'], 'ready')
        self.assertEqual(len(self.fake.mutations), before)
        rows = self.run_lan(self.user(), sec)
        self.assertEqual(self.states(rows)['lan'], 'ready')
        self.assertTrue(any(m[0] == 'sys' and m[1].startswith('systemctl disable --now ra-lan') for m in self.fake.mutations))
        self.assertNotIn('/active/lan', self.fake.boxes['eva']['files'])

    def test_lan_pc_mode_and_missing_secret(self):
        rows = self.run_lan(self.lan_user(mode='pc'), SECRETS)
        self.assertEqual(self.states(rows)['lan'], 'ready')
        rows = self.run_lan(self.lan_user(), SECRETS)
        self.assertEqual(self.states(rows)['lan'], 'waiting')
        self.assertEqual(self.states(rows)['projects'], 'ready')  # остальное контейнера не затронуто

    def test_lan_bad_profile_is_error_row_only(self):
        for bad in ('client\nremote h 1\n<ca>\nX\n</ca>\nplugin /x.so\n', 'client\n'):
            rows = self.run_lan(self.lan_user(), {**SECRETS, 'lan-eva': bad})
            self.assertEqual(self.states(rows)['lan'], 'error')
            self.assertEqual(self.states(rows)['ssh'], 'ready')
        self.assertNotIn('/etc/ra-lan/client.conf', self.fake.boxes['eva']['files'])

    def test_lan_plan_changes_nothing(self):
        self.run_user()
        n = len(self.fake.mutations)
        rows = self.run_lan(self.lan_user(), {**SECRETS, 'lan-eva': self.PROFILE}, apply=False)
        self.assertEqual(self.states(rows)['lan'], 'change')
        self.assertEqual(len(self.fake.mutations), n)

    def test_plan_changes_nothing(self):
        rows = self.run_user(apply=False)
        self.assertEqual(self.fake.mutations, [])
        self.assertEqual(self.states(rows)['container'], 'change')

    def test_new_user_created_with_key_service_and_assigned_accounts_readonly(self):
        rows = self.run_user()
        self.assertTrue(all(r['state'] == 'ready' for r in rows), rows)
        box = self.fake.boxes['eva']
        self.assertEqual(box['config']['limits.cpu'], '2')
        self.assertIn('KEY-EVA', box['files']['/home/user/.happier/servers/cloud/access.key'])
        self.assertIn('ra-happier.service', ' '.join(m[1] for m in self.fake.mutations if m[0] == 'write'))
        devs = {k: v for k, v in box['devices'].items() if k.startswith(ru.DEV)}
        self.assertEqual(len(devs), 2)  # acc1, acc2 — не gemini и не админский codex
        self.assertTrue(all(d['readonly'] == 'true' and d['source'].startswith('/home/admin/.happier/') for d in devs.values()))
        self.assertTrue(all(d['path'].startswith('/home/user/.happier/servers/cloud/daemon/connected-services/homes/claude-subscription/') for d in devs.values()))
        self.assertNotIn('KEY-EVA', json.dumps([m for m in self.fake.mutations if m[0] != 'write']))  # ключ не в argv
        self.assertIn('acc1', box['files'][ru.LABELS])

    def test_codex_and_gemini_go_to_person_happier_owner_keeps_codex_refresh(self):
        self.run_user()
        connects = [m for m in self.fake.mutations if m[0] == 'connect']
        self.assertEqual([c[3] for c in connects], ['codex'])
        sent = json.dumps(self.fake.inputs)
        self.assertNotIn('RT-C-SECRET', sent)  # настоящий refresh-токен Codex остаётся у админа
        self.assertIn(ru.OWNER_REFRESH, sent)
        self.assertEqual(self.fake.boxes['eva']['cloud'], {'openai-codex': ['main']})
        self.assertIn(['provider', 'codex'], self.fake.mutations)
        self.assertIn(['apt-libatomic'], self.fake.mutations)
        self.assertTrue(any(p.endswith('/granted/openai-codex/main.json') for p in self.fake.boxes['eva']['files']))
        # Gemini человеку ivan: Google не вращает refresh-токены — копия целиком
        self.run_user(self.user('ivan'))
        self.assertIn('RT-G', json.dumps(self.fake.inputs))
        self.assertEqual(self.fake.boxes['ivan']['cloud'], {'antigravity': ['main']})

    def test_cloud_account_revoke_and_restore(self):
        self.run_user()
        self.fake.mutations.clear()
        self.assertTrue(all(r['state'] == 'ready' for r in self.run_user()))
        self.assertEqual(self.fake.mutations, [])  # повтор без изменений
        revoked = [dict(a, assignedTo=[u for u in a.get('assignedTo', []) if u != 'eva']) for a in ACCOUNTS]
        self.run_user(accounts=revoked)
        self.assertIn(['cloud-delete', 'openai-codex', 'main'], self.fake.mutations)
        self.assertEqual(self.fake.boxes['eva']['cloud'], {'openai-codex': []})
        self.assertFalse(any('/granted/' in p for p in self.fake.boxes['eva']['files']))
        self.run_user(accounts=ACCOUNTS)
        self.assertEqual(self.fake.boxes['eva']['cloud'], {'openai-codex': ['main']})

    def test_repeat_is_zero_actions(self):
        self.run_user()
        self.fake.mutations.clear()
        rows = self.run_user()
        self.assertEqual(self.fake.mutations, [])
        self.assertTrue(all(r['state'] == 'ready' for r in rows))

    def test_second_user_does_not_touch_first(self):
        self.run_user()
        before = json.dumps(self.fake.boxes['eva'], sort_keys=True)
        rows = self.run_user(self.user('ivan'))
        self.assertTrue(all(r['state'] == 'ready' for r in rows), rows)
        self.assertEqual(json.dumps(self.fake.boxes['eva'], sort_keys=True), before)
        self.assertEqual(len([d for d in self.fake.boxes['ivan']['devices'] if d.startswith(ru.DEV)]), 1)  # acc2 (claude — монтирование); gemini — в Happier человека
        self.assertEqual(self.fake.boxes['ivan']['cloud'], {'antigravity': ['main']})

    def test_existing_container_not_recreated_or_overwritten(self):
        self.run_user()
        box = self.fake.boxes['eva']
        box['files']['/home/user/.happier/servers/cloud/access.key'] = 'USER-OWN'
        self.fake.mutations.clear()
        self.run_user()
        self.assertFalse([m for m in self.fake.mutations if m[0] in ('init', 'start')])
        self.assertEqual(box['files']['/home/user/.happier/servers/cloud/access.key'], 'USER-OWN')

    def test_grant_and_revoke_account(self):
        self.run_user()
        revoked = [dict(a, assignedTo=[u for u in a.get('assignedTo', []) if u != 'eva']) for a in ACCOUNTS]
        self.fake.boxes['eva']['devices']['own-device'] = {'type': 'disk'}
        self.run_user(accounts=revoked)
        self.assertEqual(sorted(d for d in self.fake.boxes['eva']['devices'] if not d.startswith(ru.DEV)), ['own-device', 'ra-ssh'])  # снят только ra-acc-*
        self.run_user(accounts=ACCOUNTS)
        self.assertEqual(len([d for d in self.fake.boxes['eva']['devices'] if d.startswith(ru.DEV)]), 2)

    def test_account_not_connected_by_admin_waits(self):
        import shutil
        shutil.rmtree(self.system.path(self.home / '.happier/servers/cloud/daemon/connected-services/homes/claude-subscription/acc1'))
        rows = self.run_user()
        self.assertEqual(self.states(rows)['accounts'], 'waiting')
        self.assertEqual(len([d for d in self.fake.boxes['eva']['devices'] if d.startswith(ru.DEV)]), 1)

    def test_foreign_container_with_same_name_is_not_touched(self):
        before = json.dumps(self.fake.boxes['foreign'], sort_keys=True)
        rows = self.run_user(self.user('foreign'))
        self.assertEqual(self.states(rows)['container'], 'error')
        self.assertEqual(json.dumps(self.fake.boxes['foreign'], sort_keys=True), before)
        self.assertEqual(self.fake.mutations, [])

    def test_missing_secret_waits_and_missing_image_stops(self):
        engine = ru.Engine(self.user(), self.system, ACCOUNTS, self.home, {}, HOST)
        self.assertEqual(self.states(engine.run(True))['happier'], 'waiting')
        self.fake.image = False
        self.assertEqual(self.states(self.run_user(self.user('ivan')))['image'], 'waiting')
        self.assertNotIn('ivan', self.fake.boxes)

    PCKEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPCKEYPCKEYPCKEYPCKEYPCKEYPCKEYPCKEY1 pc@home'

    def generated(self, name='eva', **ssh):
        cfg = self.user(name)
        del cfg['happier']['accessKey']
        cfg['ssh'] = {'keys': [self.PCKEY], **ssh}
        return cfg

    def test_new_account_generated_once_and_logged_in_via_stdin(self):
        cfg = self.generated()
        rows = self.run_user(cfg)
        self.assertTrue(all(r['state'] == 'ready' for r in rows), rows)
        keyfile = self.system.path(ru.STATE_DIR + '/eva/happier.key')
        key = keyfile.read_text().strip()
        self.assertTrue(ru.RECOVERY.fullmatch(key))
        self.assertEqual(keyfile.stat().st_mode & 0o777, 0o600)
        self.assertEqual(keyfile.parent.stat().st_mode & 0o777, 0o700)
        self.assertIn(key, [json.loads(i).get('key') for i in self.fake.inputs if i and i.startswith('{')])  # вход ключом через stdin
        self.assertNotIn(key, json.dumps(self.fake.mutations))  # ключа нет в argv
        self.assertEqual(self.fake.boxes['eva']['files']['/home/user/.happier/servers/cloud/access.key'], 'logged-in')
        self.assertIn('ra-happier.service', ' '.join(m[1] for m in self.fake.mutations if m[0] == 'write'))
        self.fake.mutations.clear()  # повтор: ни действий, ни нового ключа
        self.assertTrue(all(r['state'] == 'ready' for r in self.run_user(cfg)))
        self.assertEqual(self.fake.mutations, [])
        self.assertEqual(keyfile.read_text().strip(), key)
        # контейнер пересоздан (аккаунт потерян) — тот же ключ, не новый
        ru.remove(self.system, 'eva', 'eva')
        self.run_user(cfg)
        self.assertEqual(keyfile.read_text().strip(), key)

    def test_config_recovery_key_is_used_not_generated(self):
        own = 'ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-ABCDE-AB'
        engine = ru.Engine(self.user(), self.system, ACCOUNTS, self.home, {'happier-access-key-eva': own}, HOST)
        self.assertTrue(all(r['state'] == 'ready' for r in engine.run(True)))
        self.assertIn(own, [json.loads(i).get('key') for i in self.fake.inputs if i and i.startswith('{')])
        self.assertFalse(self.system.path(ru.STATE_DIR + '/eva/happier.key').exists())

    def test_ssh_port_stable_unique_and_proxy_to_container(self):
        self.run_user(self.generated())
        dev = self.fake.boxes['eva']['devices'][ru.SSH_DEVICE]
        self.assertEqual((dev['listen'], dev['connect']), ('tcp:0.0.0.0:22001', 'tcp:127.0.0.1:22'))
        self.run_user(self.generated('ivan'))
        self.assertEqual(self.fake.boxes['ivan']['devices'][ru.SSH_DEVICE]['listen'], 'tcp:0.0.0.0:22002')
        self.run_user(self.generated())  # повтор — тот же порт
        self.assertEqual(self.fake.boxes['eva']['devices'][ru.SSH_DEVICE]['listen'], 'tcp:0.0.0.0:22001')
        self.run_user(self.generated(port=22050))  # явный порт из конфига меняет proxy, а не создаёт второй
        self.assertEqual(self.fake.boxes['eva']['devices'][ru.SSH_DEVICE]['listen'], 'tcp:0.0.0.0:22050')

    def test_pc_key_goes_to_container_not_host_and_is_not_duplicated(self):
        self.run_user(self.generated())
        keys = self.fake.boxes['eva']['files']['/home/user/.ssh/authorized_keys']
        self.assertEqual(keys.split('\n').count(self.PCKEY), 1)
        self.fake.boxes['eva']['files']['/home/user/.ssh/authorized_keys'] = 'ssh-ed25519 OWNKEY own\n' + keys
        self.run_user(self.generated())
        self.assertIn('OWNKEY', self.fake.boxes['eva']['files']['/home/user/.ssh/authorized_keys'])
        self.assertNotIn('/root/.ssh/authorized_keys', json.dumps(self.fake.mutations))
        for bad in ('command="x" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPCKEYPCKEYPCKEY1', 'ssh-ed25519 AAAA\nssh-rsa BBBB', 'x'):
            with self.assertRaises(ru.Error):
                ru.validate({**self.generated(), 'ssh': {'keys': [bad]}})

    def test_web_installed_in_container_and_idempotent(self):
        self.run_user(self.generated())
        box = self.fake.boxes['eva']
        self.assertIn('/usr/local/lib/remoteagents/server/happier_web.py', box['files'])
        self.assertIn('ExecStart=/usr/bin/python3 -I /usr/local/lib/remoteagents/server/happier_web.py serve', box['files']['/etc/systemd/system/ra-happier-web.service'])
        self.assertEqual(len([m for m in self.fake.mutations if m[0] == 'update']), 1)

    def test_disk_installed_in_container_and_idempotent(self):
        rows = self.run_user(self.generated())
        self.assertEqual(self.states(rows)['disk'], 'ready')
        box = self.fake.boxes['eva']
        base = '/home/user/.local/share/remote-disk/'
        self.assertIn('RemoteDisk', box['files'][base + 'server-disk.sh'][:2000] + 'RemoteDisk')  # скрипт положен
        self.assertIn('bootstrap', box['files'][base + 'server-disk.sh'])
        self.assertIn('remoteagents-syncthing', ''.join(m[1] for m in self.fake.mutations if m[0] == 'disk'))
        self.assertIn('Description=RemoteDisk Syncthing', box['files']['/home/user/.config/systemd/user/remoteagents-syncthing.service'])
        before = len(self.fake.mutations)
        rows = self.run_user(self.generated())
        self.assertEqual(self.states(rows)['disk'], 'ready')
        self.assertEqual(len([m for m in self.fake.mutations[before:] if m[0] in ('disk', 'disk-dirs', 'write')]), 0)

    def test_ralab_installed_in_container_and_idempotent(self):
        rows = self.run_user(self.generated())
        self.assertEqual(self.states(rows)['lab'], 'ready')
        box = self.fake.boxes['eva']
        self.assertIn('def cmd_session', box['files']['/home/user/.local/share/ra-lab/ra_lab.py'])
        self.assertIn('ra_lab.py', box['files']['/home/user/.local/bin/ra-lab'])
        self.assertEqual(len([m for m in self.fake.mutations if m[0] == 'ralab-smoke']), 1)
        self.assertTrue(any('install -d' in str(m) and '.local/share' in str(m) for m in self.fake.mutations))
        limits = box['files']['/etc/ssh/sshd_config.d/20-ra-limits.conf']
        for want in ('ClientAliveInterval 15', 'ClientAliveCountMax 3', 'MaxStartups 30:50:100', 'LoginGraceTime 20'):
            self.assertIn(want, limits)
        before = len(self.fake.mutations)
        rows = self.run_user(self.generated())
        self.assertEqual(self.states(rows)['lab'], 'ready')
        self.assertEqual([m for m in self.fake.mutations[before:] if 'ra-lab' in str(m) or '20-ra-limits' in str(m)], [])

    def test_disk_plan_changes_nothing_and_folders_validated(self):
        self.run_user(self.generated(), apply=False)
        self.assertEqual([m for m in self.fake.mutations if m[0] in ('disk', 'disk-dirs')], [])
        with self.assertRaises(ru.Error):
            ru.validate(self.user(disk={'folders': ['../x']}))
        ru.validate(self.user(disk={'folders': ['Project-1', 'a.b']}))

    def test_existing_dhcp_container_gets_fixed_ip_from_config(self):
        self.run_user(self.generated())
        box = self.fake.boxes['eva']
        host = {**HOST, 'users': [{'name': 'eva', 'ip': '10.200.0.141', 'file': '/x'}]}
        eng = ru.Engine(self.generated(), self.system, ACCOUNTS, self.home, SECRETS, host)
        eng.run(True)
        self.assertTrue(any('ipv4.address=10.200.0.141' in m for m in self.fake.mutations))
        n = len(self.fake.mutations)
        eng.run(True)  # повтор: адрес уже закреплён, новых изменений нет
        self.assertEqual(self.fake.mutations[n:], [])

    def test_show_for_pc_config(self):
        self.run_user(self.generated())
        self.fake.boxes['eva']['files']['/etc/ssh/ssh_host_ed25519_key.pub'] = 'ssh-ed25519 HOSTKEY root@eva\n'
        info = ru.show(self.system, 'eva', '77.0.0.1')
        self.assertEqual((info['address'], info['port'], info['login'], info['hostKey']), ('77.0.0.1', 22001, 'user', 'ssh-ed25519 HOSTKEY'))
        self.assertNotIn('value', info['happier']['key'])
        self.assertEqual(info['happier']['key']['secret'], 'happier-access-key-eva')
        self.assertTrue(ru.RECOVERY.fullmatch(ru.show(self.system, 'eva', '', True)['happier']['key']['value']))
        with self.assertRaises(ru.Error):
            ru.show(self.system, 'foreign')

    def test_list_and_remove_only_ours_with_confirm(self):
        self.run_user()
        self.assertEqual([n for n, _ in ru.list_users(self.system)], ['eva'])
        with self.assertRaises(ru.Error):
            ru.remove(self.system, 'foreign', 'foreign')
        with self.assertRaises(ru.Error):
            ru.remove(self.system, 'eva', '')
        ru.remove(self.system, 'eva', 'eva')
        self.assertNotIn('eva', self.fake.boxes)
        self.assertIn('foreign', self.fake.boxes)
        self.assertEqual([m[0] for m in self.fake.mutations[-3:]], ['snapshot', 'publish', 'delete'])


if __name__ == '__main__':
    unittest.main()
