#!/usr/bin/env python3
import base64
import importlib.util
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
MCP = ROOT / 'multiuser' / 'codex-laptop' / 'laptop_mcp.py'
spec = importlib.util.spec_from_file_location('laptop_mcp', MCP)
mcp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mcp)

ENV_KEYS = ['LAPTOP_SSH_HOST', 'LAPTOP_MOUNT', 'LAPTOP_DISK', 'LAPTOP_BASH', 'LAPTOP_SSH', 'LAPTOP_MAX_OUTPUT']


def fake_ssh(directory, code=3, out=''):
    path = Path(directory) / 'fakessh'
    path.write_text('#!/bin/sh\nfor a in "$@"; do printf "ARG:%s\\n" "$a"; done\nprintf %s ' + repr(out) + '\nexit ' + str(code) + '\n')
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return str(path)


def script_from_argv(text):
    m = re.search(r'printf %s ([A-Za-z0-9+/=]+) \| base64', text)
    return base64.b64decode(m.group(1)).decode('utf-8')


class EnvCase(unittest.TestCase):
    def setUp(self):
        self.saved = {k: os.environ.pop(k, None) for k in ENV_KEYS}
        self.tmp = tempfile.TemporaryDirectory()

    def tearDown(self):
        for k, v in self.saved.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self.tmp.cleanup()


class PathTests(EnvCase):
    def test_to_laptop(self):
        self.assertEqual(mcp.to_laptop('/home/evgeniy/laptop'), '/c/Users/user/Disk')
        self.assertEqual(mcp.to_laptop('/home/evgeniy/laptop/App/src'), '/c/Users/user/Disk/App/src')
        self.assertEqual(mcp.to_laptop('C:/Users/x'), '/c/Users/x')
        self.assertEqual(mcp.to_laptop('D:\\a\\b'), '/d/a/b')
        with self.assertRaises(ValueError):
            mcp.to_laptop('/etc')
        with self.assertRaises(ValueError):
            mcp.to_laptop('/home/evgeniy/laptopX')

    def test_map_command(self):
        self.assertEqual(mcp.map_command('ls /home/evgeniy/laptop/A && cat /home/evgeniy/laptop/B'),
                         'ls /c/Users/user/Disk/A && cat /c/Users/user/Disk/B')

    def test_map_output(self):
        m = '/home/evgeniy/laptop'
        self.assertEqual(mcp.map_output('C:\\Users\\user\\Disk\\A\\b.txt'), m + '/A/b.txt')
        self.assertEqual(mcp.map_output('c:/users/user/disk/A'), m + '/A')
        self.assertEqual(mcp.map_output('/C/Users/user/Disk/A'), m + '/A')
        self.assertEqual(mcp.map_output('x /c/Users/user/Disk end'), 'x ' + m + ' end')

    def test_truncate(self):
        self.assertEqual(mcp.truncate('abc', 10), 'abc')
        t = mcp.truncate('a' * 30 + 'b' * 60, 30)
        self.assertTrue(t.startswith('a' * 10))
        self.assertTrue(t.endswith('b' * 20))
        self.assertIn('...[обрезано 60 символов]...', t)

    def test_decode(self):
        self.assertEqual(mcp.decode('привет'.encode('utf-8')), 'привет')
        self.assertEqual(mcp.decode('привет'.encode('cp866')), 'привет')


class ExecTests(EnvCase):
    def test_argv_and_exit_code(self):
        os.environ['LAPTOP_SSH'] = fake_ssh(self.tmp.name)
        text, err = mcp.laptop_exec({'command': "echo a'b /home/evgeniy/laptop/x", 'workdir': '/home/evgeniy/laptop/App'})
        self.assertFalse(err)
        self.assertIn('exit=3', text)
        self.assertIn('ARG:laptop', text)
        self.assertIn('bash.exe" -lc "source <(printf %s ', text)
        script = script_from_argv(text)
        self.assertTrue(script.startswith("cd '/c/Users/user/Disk/App' || exit 97\n"))
        self.assertIn("echo a'b /c/Users/user/Disk/x", script)

    def test_ssh_255(self):
        os.environ['LAPTOP_SSH'] = fake_ssh(self.tmp.name, code=255)
        text, _ = mcp.laptop_exec({'command': 'true'})
        self.assertTrue(text.startswith('ssh к ноутбуку не удался'))
        self.assertIn('exit=255', text)

    def test_bad_workdir(self):
        text, err = mcp.laptop_exec({'command': 'true', 'workdir': '/etc'})
        self.assertTrue(err)
        self.assertIn('вне /home/evgeniy/laptop', text)

    def test_timeout(self):
        p = Path(self.tmp.name) / 'slow'
        p.write_text('#!/bin/sh\nexec sleep 5\n')
        p.chmod(0o755)
        os.environ['LAPTOP_SSH'] = str(p)
        text, err = mcp.laptop_exec({'command': 'true', 'timeout_sec': 1})
        self.assertTrue(err)
        self.assertEqual(text, 'TIMEOUT после 1 с')


class HandshakeTests(EnvCase):
    def test_jsonrpc(self):
        env = dict(os.environ, LAPTOP_SSH=fake_ssh(self.tmp.name, out='hi'))
        reqs = [
            {'jsonrpc': '2.0', 'id': 1, 'method': 'initialize', 'params': {'protocolVersion': '2025-03-26'}},
            {'jsonrpc': '2.0', 'method': 'notifications/initialized'},
            {'jsonrpc': '2.0', 'id': 2, 'method': 'tools/list'},
            {'jsonrpc': '2.0', 'id': 3, 'method': 'tools/call',
             'params': {'name': 'laptop_exec', 'arguments': {'command': 'echo 1'}}},
            {'jsonrpc': '2.0', 'id': 4, 'method': 'nope'},
        ]
        p = subprocess.run([sys.executable, str(MCP)], input='\n'.join(json.dumps(r) for r in reqs) + '\n',
                           capture_output=True, text=True, env=env, timeout=20)
        by_id = {}
        for line in p.stdout.splitlines():
            o = json.loads(line)
            by_id[o['id']] = o
        self.assertEqual(by_id[1]['result']['protocolVersion'], '2025-03-26')
        self.assertEqual(by_id[1]['result']['serverInfo']['name'], 'laptop')
        self.assertEqual([t['name'] for t in by_id[2]['result']['tools']], ['laptop_exec'])
        self.assertEqual(by_id[2]['result']['tools'][0]['inputSchema']['required'], ['command'])
        self.assertIn('exit=3', by_id[3]['result']['content'][0]['text'])
        self.assertFalse(by_id[3]['result']['isError'])
        self.assertEqual(by_id[4]['error']['code'], -32601)


if __name__ == '__main__':
    unittest.main()
