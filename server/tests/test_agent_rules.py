import importlib.machinery
import importlib.util
import json
import subprocess
import unittest
from pathlib import Path

_m = Path(__file__).resolve().parents[1] / 'multiuser'
_l = importlib.machinery.SourceFileLoader('ra_agent_rules_apply', str(_m / 'ra-agent-rules-apply'))
ar = importlib.util.module_from_spec(importlib.util.spec_from_loader('ra_agent_rules_apply', _l))
_l.exec_module(ar)
HOOK = str(_m / 'templates' / 'ra-claude-bash-guard.py')


def hook(cmd):
    return subprocess.run(['python3', HOOK], input=json.dumps({'tool_input': {'command': cmd}}), text=True, capture_output=True).returncode


class Block(unittest.TestCase):
    def test_block_with_path(self):
        b = ar.render_block('C:\\Users\\n\\Documents\\proj', 'c', 'Николая', 'Николаю')
        self.assertTrue(b.startswith(ar.OPEN) and b.endswith(ar.CLOSE))
        self.assertIn('~/work/proj', b)
        self.assertIn('C:/Users/n/Documents/proj', b)
        self.assertNotIn('@', b)

    def test_block_without_path(self):
        b = ar.render_block(None, 'c', 'хозяина', 'хозяину')
        self.assertNotIn('@', b)


class Hook(unittest.TestCase):
    def test_blocked(self):
        for c in ['node_modules/.bin/tsc --noEmit', 'node node_modules/typescript/bin/tsc', 'node ./node_modules/vite/bin/vite.js build',
                  '/usr/bin/npm install', 'ALLOW_HEAVY_HERE=1 npm i', 'corepack pnpm i']:
            self.assertEqual(hook(c), 2, c)

    def test_allowed(self):
        for c in ['git status', 'ls -la', 'ssh pc "cd /d C:\\p && node_modules\\.bin\\tsc"', 'mutagen sync flush && ssh pc "cd x; node node_modules/typescript/bin/tsc"', 'npm -v']:
            self.assertEqual(hook(c), 0, c)


if __name__ == '__main__':
    unittest.main()
