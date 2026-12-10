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


if __name__ == '__main__':
    unittest.main()
