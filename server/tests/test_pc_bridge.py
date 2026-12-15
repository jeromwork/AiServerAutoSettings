import importlib.machinery
import importlib.util
import unittest
from pathlib import Path

_p = Path(__file__).resolve().parents[1] / 'multiuser' / 'ra-pc-bridge-apply'
_l = importlib.machinery.SourceFileLoader('ra_pc_bridge_apply', str(_p))
pb = importlib.util.module_from_spec(importlib.util.spec_from_loader('ra_pc_bridge_apply', _l))
_l.exec_module(pb)


class MergeConfig(unittest.TestCase):
    def test_new_block_without_host_is_idempotent(self):
        a = pb.merge_config('', None, None)
        self.assertIn('# HostName', a)
        self.assertEqual(pb.merge_config(a, None, None), a)

    def test_existing_block_kept_and_completed(self):
        old = 'Host pc\n  HostName 1.2.3.4\n  User admin\n\nHost y\n  User b\n'
        new = pb.merge_config(old, None, None)
        self.assertIn('HostName 1.2.3.4', new)
        self.assertIn('User admin', new)
        self.assertIn('IdentitiesOnly yes', new)
        self.assertTrue(new.endswith('Host y\n  User b\n'))
        self.assertEqual(pb.merge_config(new, None, None), new)

    def test_explicit_host_overrides_hostname(self):
        new = pb.merge_config('Host pc\n  HostName 1.2.3.4\n', '5.6.7.8', None)
        self.assertIn('HostName 5.6.7.8', new)
        self.assertNotIn('1.2.3.4', new)


class Nft(unittest.TestCase):
    def test_valid_pc_ip(self):
        self.assertTrue(pb.valid_pc_ip('192.168.87.23'))
        for bad in ('192.168.87.188', '192.168.87.25', '192.168.88.5', '192.168.87.0', 'host', '10.0.0.1'):
            self.assertFalse(pb.valid_pc_ip(bad), bad)

    def test_pairs_roundtrip(self):
        p = {'a': ('192.168.87.1', '10.200.0.5')}
        self.assertEqual(pb.read_pairs(pb.render_pairs(p)), p)

    def test_render_default_deny(self):
        t = pb.render_nft({})
        self.assertIn('ip daddr 192.168.87.0/24 counter drop', t)
        self.assertNotIn('elements = { 192', t.split('pc_owner')[1])
        self.assertIn('192.168.87.188', t)

    def test_render_pair(self):
        t = pb.render_nft({'n': ('192.168.87.23', '10.200.0.53'), 'e': ('192.168.87.251', '10.200.0.144')})
        self.assertIn('192.168.87.251 . 10.200.0.144, 192.168.87.23 . 10.200.0.53', t)

    def test_pc_host_from_config(self):
        self.assertEqual(pb.pc_host_from_config('Host pc\n  HostName 192.168.87.23\n'), '192.168.87.23')
        self.assertIsNone(pb.pc_host_from_config('Host pc\n  # HostName <x>\n'))


if __name__ == '__main__':
    unittest.main()
