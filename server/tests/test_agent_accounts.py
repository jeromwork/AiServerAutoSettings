#!/usr/bin/env python3
"""agentAccounts: подмена системы, живой `happier connect` не запускается."""
import json
import subprocess
import tempfile
import unittest
from test_server_apply import app, config
from test_server_components import UserServices, comp

HOME = '/home/worker'
PROFILES = HOME + '/.happier/servers/cloud/daemon/connected-services/homes'


class Accounts(UserServices):
    def __init__(self, root):
        super().__init__(root)
        self.logins = []
        self.login_code = 0
        self.system.login_runner = self.login

    def login(self, args, timeout):
        self.logins.append((args, timeout))
        return self.login_code

    def run(self, args, **kw):
        if args[0] == 'runuser' and 'setsid' in args:
            self.calls.append(args)
            self.stdin = kw.get('input')
            return subprocess.CompletedProcess(args, self.connect_code, '', '')
        return super().run(args, **kw)

    connect_code = 0


class AccountTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.f = Accounts(self.tmp.name)
        self.f.vendor['happier'] = '0.2.17'
        self.f.write(HOME + '/.happier/servers/cloud/access.key', 'x')
        self.c = config(); self.c['lan'] = []; self.c.pop('telegramGateway')
        self.c['agentAccounts'] = [{'id': 'acc1', 'service': 'claude', 'label': 'acc1 — 20$', 'token': {'secret': 'agent-claude-acc1'}}]
        self.mod = app.module('agent_accounts')

    def row(self, e, key):
        return next(r for r in e.rows if r['part'] == 'agentAccounts:' + key)

    def test_token_goes_through_stdin_not_argv(self):
        e = self.f.engine(self.c, {'agent-claude-acc1': 'TOKEN_SENTINEL'})
        self.mod.reconcile_one(e, self.c['agentAccounts'][0], True)
        self.assertEqual(self.row(e, 'claude-subscription/acc1')['state'], 'ready')
        call = next(a for a in self.f.calls if 'setsid' in a)
        self.assertIn('--setup-token', call); self.assertIn('--profile', call)
        self.assertNotIn('TOKEN_SENTINEL', json.dumps(self.f.calls)); self.assertNotIn('TOKEN_SENTINEL', json.dumps(e.rows))
        self.assertEqual(self.f.stdin, 'TOKEN_SENTINEL\n')
        self.assertIn('claude-subscription/acc1', e.receipts['agent-accounts']['done'])

    def test_missing_token_secret_waits(self):
        e = self.f.engine(self.c, {})
        with self.assertRaises(app.Missing):
            self.mod.reconcile_one(e, self.c['agentAccounts'][0], True)

    def test_browser_login_when_no_token_waits_for_process(self):
        self.c['agentAccounts'] = [{'id': 'acc2', 'service': 'claude', 'label': 'acc2 — 100$'},
                                   {'id': 'x', 'service': 'codex', 'label': 'cx'}, {'id': 'g', 'service': 'gemini', 'label': 'gm'}]
        e = self.f.engine(self.c, {})
        for item in self.c['agentAccounts']:
            self.mod.reconcile_one(e, item, True)
        (c, ct), (x, _), (g, _) = self.f.logins
        self.assertEqual(ct, self.mod.LOGIN_TIMEOUT)
        self.assertTrue({'--oauth', '--paste', '--no-open'} <= set(c)); self.assertIn('--device', x); self.assertEqual(g[-1], '--paste')
        self.assertFalse(any('setsid' in a for a in self.f.calls))
        self.f.login_code = 1
        self.f.path(PROFILES).exists() or None
        e = self.f.engine(self.c, {}); bad = {'id': 'new', 'service': 'gemini', 'label': 'n'}
        self.mod.reconcile_one(e, bad, True)
        self.assertEqual(self.row(e, 'antigravity/new')['state'], 'error')

    def test_existing_profile_is_untouched(self):
        self.f.write(PROFILES + '/claude-subscription/acc1/marker', 'SECRET_CREDENTIALS')
        e = self.f.engine(self.c, {})
        self.mod.reconcile_one(e, self.c['agentAccounts'][0], True)
        self.assertEqual(self.row(e, 'claude-subscription/acc1')['state'], 'ready')
        self.assertFalse(any('setsid' in a for a in self.f.calls)); self.assertEqual(self.f.logins, [])
        self.assertEqual(self.f.path(PROFILES + '/claude-subscription/acc1/marker').read_text(), 'SECRET_CREDENTIALS')

    def test_plan_does_not_connect(self):
        e = self.f.engine(self.c, {})
        self.mod.reconcile_one(e, self.c['agentAccounts'][0], False)
        self.assertEqual(self.row(e, 'claude-subscription/acc1')['state'], 'change')
        self.assertFalse(any('setsid' in a for a in self.f.calls))

    def test_no_happier_login_waits(self):
        self.f.path(HOME + '/.happier/servers/cloud/access.key').unlink()
        e = self.f.engine(self.c, {'agent-claude-acc1': 'T'})
        self.mod.reconcile_one(e, self.c['agentAccounts'][0], True)
        self.assertEqual(self.row(e, 'claude-subscription/acc1')['state'], 'waiting')

    def test_removed_account_only_reported(self):
        self.f.write('/var/lib/remoteagents/server-apply/receipts.json', json.dumps({'agent-accounts': {'done': ['antigravity/old'], 'known': ['antigravity/old']}}))
        e = self.f.engine(self.c, {})
        self.mod.note_removed(e, False)
        self.assertIn('antigravity/old', next(r for r in e.rows if r['part'] == 'agentAccountsRemoved')['summary'])
        self.assertFalse(any(a[0] == 'rm' for a in self.f.calls))

    def test_labels_for_all_services_and_happier_web(self):
        accounts = [{'id': 'a', 'service': 'claude', 'label': 'A'}, {'id': 'b', 'service': 'codex', 'label': 'B'},
                    {'id': 'c', 'service': 'codex', 'label': 'C', 'token': {'secret': 'k', 'kind': 'apiKey'}}, {'id': 'd', 'service': 'gemini', 'label': 'D'}]
        self.assertEqual(self.mod.labels(accounts), {'claude-subscription/a': 'A', 'openai-codex/b': 'B', 'openai/c': 'C', 'antigravity/d': 'D'})
        self.assertEqual(comp.accounts_module().labels(accounts[:1]), {'claude-subscription/a': 'A'})

    def test_codex_subscription_token_is_imported_not_api_key(self):
        item = {'id': 'cx', 'service': 'codex', 'label': 'cx', 'token': {'secret': 'cx-auth'}}
        auth = json.dumps({'tokens': {'access_token': 'AUTH_SENTINEL'}})
        e = self.f.engine(self.c, {'cx-auth': auth})
        self.mod.reconcile_one(e, item, True)
        call = next(a for a in self.f.calls if 'setsid' in a)
        self.assertIn('--import', call); self.assertNotIn('--api-key', call); self.assertEqual(self.mod.service_id(item), 'openai-codex')
        self.assertNotIn('AUTH_SENTINEL', json.dumps(self.f.calls)); self.assertEqual(self.f.stdin, auth)
        self.assertEqual(self.row(e, 'openai-codex/cx')['state'], 'ready')

    def test_api_key_only_when_explicit(self):
        item = {'id': 'k', 'service': 'codex', 'label': 'k', 'token': {'secret': 'k1', 'kind': 'apiKey'}}
        e = self.f.engine(self.c, {'k1': 'sk-SENTINEL'})
        self.mod.reconcile_one(e, item, True)
        self.assertIn('--api-key', next(a for a in self.f.calls if 'setsid' in a)); self.assertEqual(self.mod.service_id(item), 'openai')

    def test_label_drift_changes_only_label(self):
        item = self.c['agentAccounts'][0]
        self.f.write(PROFILES + '/claude-subscription/acc1/marker', 'KEEP')
        self.f.write(HOME + '/.config/remoteagents/happier-web.json', json.dumps({'accountLabels': {'claude-subscription/acc1': 'old'}}))
        e = self.f.engine(self.c, {})
        self.mod.reconcile_one(e, item, False)
        row = self.row(e, 'claude-subscription/acc1')
        self.assertEqual(row['state'], 'change'); self.assertIn('old', row['summary'])
        e = self.f.engine(self.c, {})
        self.mod.reconcile_one(e, item, True)
        self.assertFalse(any('setsid' in a for a in self.f.calls)); self.assertEqual(self.f.logins, [])
        self.assertEqual(self.f.path(PROFILES + '/claude-subscription/acc1/marker').read_text(), 'KEEP')
        self.f.write(HOME + '/.config/remoteagents/happier-web.json', json.dumps({'accountLabels': {'claude-subscription/acc1': item['label']}}))
        e = self.f.engine(self.c, {}); self.mod.reconcile_one(e, item, False)
        self.assertEqual(self.row(e, 'claude-subscription/acc1')['state'], 'ready')

    def test_assigned_to_validation(self):
        base = {'id': 'a', 'service': 'claude', 'label': 'A'}
        self.mod.validate([{**base, 'assignedTo': ['ivan', 'olga_2']}]); self.mod.validate([{**base, 'assignedTo': []}])
        for bad in (['Ivan'], ['a', 'a'], 'ivan', [1]):
            with self.subTest(bad=bad), self.assertRaises(self.mod.Error):
                self.mod.validate([{**base, 'assignedTo': bad}])

    def test_validation(self):
        ok = [{'id': 'a', 'service': 'claude', 'label': 'A'}]
        self.assertEqual(self.mod.validate(ok), ok)
        bad = [[{'id': 'a b', 'service': 'claude', 'label': 'A'}], [{'id': 'a', 'service': 'x', 'label': 'A'}],
               [{'id': 'a', 'service': 'claude', 'label': ''}], [{'id': 'a', 'service': 'gemini', 'label': 'A', 'token': {'secret': 'k'}}],
               [{'id': 'a', 'service': 'claude', 'label': 'A', 'token': {'secret': 'BAD'}}], [{'id': 'a', 'service': 'claude', 'label': 'A', 'x': 1}],
               ok + ok, 'nope']
        for item in bad:
            with self.subTest(item=item), self.assertRaises(self.mod.Error):
                self.mod.validate(item)
        self.c['agentAccounts'] = bad[0]
        with self.assertRaises(app.Error):
            app.validate(self.c)
        self.c['agentAccounts'] = ok; self.c['agents'] = {'gemini': {'enabled': True, 'installUrl': 'https://example.org/i.sh'}}
        app.validate(self.c)

    def test_gemini_agent_default_official_installer(self):
        e = self.f.engine(self.c, {})
        self.assertFalse(comp.gemini(e, {'enabled': True}, False))
        self.assertEqual(e.rows[-1]['state'], 'change')
        self.f.write(HOME + '/.local/bin/agy', 'bin')
        self.assertTrue(comp.gemini(e, {'enabled': True}, False))


if __name__ == '__main__':
    unittest.main()
