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
            out = json.dumps([{'name': n, 'status': 'Running', 'profiles': b['profiles'], 'config': b['config'], 'devices': b['devices']}
                              for n, b in self.boxes.items() if len(a) < 2 or a[1] == '--format' or a[1] == n])
        elif a[0] == 'init':
            self.mutations.append(a)
            self.boxes[a[2]] = {'profiles': [a[4]], 'config': {}, 'devices': {}, 'files': {}}
        elif a[0] == 'config' and a[1] == 'set':
            self.mutations.append(a)
            self.boxes[a[2]]['config'][a[3]] = a[4]
        elif a[:3] == ['config', 'device', 'override']:
            self.mutations.append(a)
        elif a[:3] == ['config', 'device', 'add']:
            self.mutations.append(a)
            self.boxes[a[3]]['devices'][a[4]] = dict(kv.split('=', 1) for kv in a[6:])
        elif a[:3] == ['config', 'device', 'remove']:
            self.mutations.append(a)
            del self.boxes[a[3]]['devices'][a[4]]
        elif a[0] == 'start':
            self.mutations.append(a)
        elif a[0] == 'exec':
            box = self.boxes[a[1]]
            if a[3] == 'sh':
                script = a[5]
                m = re.match(r'test -[sfe] (\S+)$', script)
                if m:
                    code = 0 if m.group(1) in box['files'] else 1
                elif script.startswith('cat ') and '>' not in script:
                    path = script[4:]
                    code, out = (0, box['files'][path]) if path in box['files'] else (1, '')
                else:
                    self.mutations.append(['write', script])
                    self.inputs.append(input)
                    box['files'][re.search(r'cat > (\S+)', script).group(1)] = input
            elif a[3:5] == ['runuser', '-u']:
                self.mutations.append(a[3:])
                box['files'][a[-1]] = 'x'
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
        for svc, ident in (('claude-subscription', 'acc1'), ('claude-subscription', 'acc2'), ('gemini', 'main')):
            (base / svc / ident).mkdir(parents=True)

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
        devs = box['devices']
        self.assertEqual(len(devs), 2)  # acc1, acc2 — не gemini и не админский codex
        self.assertTrue(all(d['readonly'] == 'true' and d['source'].startswith('/home/admin/.happier/') for d in devs.values()))
        self.assertTrue(all(d['path'].startswith('/home/user/.happier/servers/cloud/daemon/connected-services/homes/claude-subscription/') for d in devs.values()))
        self.assertNotIn('KEY-EVA', json.dumps([m for m in self.fake.mutations if m[0] != 'write']))  # ключ не в argv
        self.assertIn('acc1', box['files'][ru.LABELS])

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
        self.assertEqual(len(self.fake.boxes['ivan']['devices']), 2)  # acc2, gemini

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
        self.assertEqual(sorted(self.fake.boxes['eva']['devices']), ['own-device'])  # снят только ra-acc-*
        self.run_user(accounts=ACCOUNTS)
        self.assertEqual(len([d for d in self.fake.boxes['eva']['devices'] if d.startswith(ru.DEV)]), 2)

    def test_account_not_connected_by_admin_waits(self):
        import shutil
        shutil.rmtree(self.system.path(self.home / '.happier/servers/cloud/daemon/connected-services/homes/claude-subscription/acc1'))
        rows = self.run_user()
        self.assertEqual(self.states(rows)['accounts'], 'waiting')
        self.assertEqual(len(self.fake.boxes['eva']['devices']), 1)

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
