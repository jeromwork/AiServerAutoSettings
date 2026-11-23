"""Тест сборки конфига и маскировки lan_poc.py: без сети и без sing-box."""
import contextlib, io, json, os, sys, tempfile, unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import lan_poc  # noqa: E402

VLESS = {'type': 'vless', 'tag': 'v', 'server': '203.0.113.1', 'server_port': 443, 'uuid': 'UUID-SECRET', 'flow': 'xtls-rprx-vision',
         'tls': {'enabled': True, 'reality': {'enabled': True, 'public_key': 'PUB-SECRET', 'short_id': 'SID-SECRET'}}}
SSH = {'type': 'ssh', 'tag': 's', 'server': '203.0.113.1', 'user': 'u', 'private_key_path': 'k', 'host_key': ['ssh-ed25519 AAAA'], 'detour': 'x'}
ENTRY = {'server': '198.51.100.7', 'sni': 'sni.example', 'cover': 'cover.example',
         'ports': {'hy2': 1, 'hy2_obfs': 2, 'tuic': 3, 'trojan': 4, 'reality': 5, 'shadowtls': 6},
         'secrets': {'hy2': 'HY2-SECRET', 'hy2_obfs': 'OBFS-SECRET', 'tuic_uuid': 'TU', 'tuic': 'TP', 'trojan': 'TR', 'vless_uuid': 'VU',
                     'reality_public': 'RP', 'short_id': 'SI', 'shadowtls': 'ST', 'ss': 'SS', 'ws_uuid': 'WU', 'ws_path': '/WS-SECRET'}}


class Args:
    def __init__(self, **kw):
        self.__dict__.update(dict(mode='auto', kinds=None, server=None), **kw)


class LanPocTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        d = self.tmp.name
        os.makedirs(os.path.join(d, 'secrets', 'entries'))
        for name, data in (('secrets/entries/rd-entry.json', ENTRY), ('hop.conf', None)):
            with open(os.path.join(d, name), 'w') as f:
                f.write(json.dumps(data) if data else 'Host h\n HostName 192.0.2.9\n Port 2222\n User hopper\n IdentityFile "%s"\n' % os.path.join(d, 'key'))
        self.cfg = {'transport': {'cacheRoot': d, 'entries': [{'name': 'rd-entry'}], 'relays': [{'name': 'r1', 'host': '192.0.2.5', 'port': 8443}],
                                  'hops': [{'name': 'h1', 'configPath': os.path.join(d, 'hop.conf'), 'hostKey': ['ssh-ed25519 BBBB']}]}}

    def tearDown(self):
        self.tmp.cleanup()

    def test_mask_hides_every_secret(self):
        found = set()
        text = json.dumps(lan_poc.mask(lan_poc.make_config([VLESS, SSH], 'v', 1080), found))
        for secret in ('UUID-SECRET', 'PUB-SECRET', 'SID-SECRET'):
            self.assertNotIn(secret, text)
            self.assertIn(secret, found)
        self.assertEqual(VLESS['uuid'], 'UUID-SECRET')  # исходные данные не тронуты

    def test_config_is_minimal(self):
        c = lan_poc.make_config([VLESS], 'v', 1234)
        self.assertEqual(c['inbounds'], [{'type': 'mixed', 'tag': 'poc-in', 'listen': '127.0.0.1', 'listen_port': 1234}])
        self.assertEqual(c['route'], {'final': 'v'})
        self.assertNotIn('tun', json.dumps(c))

    def test_auto_builds_only_paths_through_sparfum(self):
        modes, miss = lan_poc.build_modes([VLESS, SSH], {'serverAddress': '203.0.113.1'}, self.cfg, Args(), self.tmp.name)
        self.assertEqual(miss, {})
        self.assertEqual(sorted(modes), sorted(['entry:rd-entry/' + k for k in ('hy2', 'hy2obfs', 'tuic', 'trojan', 'reality', 'shadowtls', 'ws-direct')]
                                              + ['relay:r1', 'hop:h1']))
        outs, final = modes['relay:r1']
        self.assertEqual((outs[0]['server'], outs[0]['server_port'], final), ('192.0.2.5', 8443, 'vless-relay-r1'))
        outs, final = modes['hop:h1']
        self.assertEqual((outs[0]['server'], outs[0]['server_port'], outs[0]['user']), ('192.0.2.9', 2222, 'hopper'))
        self.assertEqual((outs[1]['detour'], outs[1]['server'], final), ('hop-h1', '203.0.113.1', 'vless-sshhop-h1'))
        self.assertEqual(outs[0]['host_key_algorithms'], ['ssh-ed25519'])
        self.assertEqual([o['tag'] for o in modes['entry:rd-entry/shadowtls'][0]], ['stls-rd-entry', 'shadowtls-rd-entry'])

    def test_kinds_filter_and_direct_modes_only_when_explicit(self):
        modes, _ = lan_poc.build_modes([VLESS], {}, self.cfg, Args(mode='entry', kinds=['reality']), self.tmp.name)
        self.assertEqual(list(modes), ['entry:rd-entry/reality'])
        modes, _ = lan_poc.build_modes([VLESS, SSH], {}, self.cfg, Args(mode='vless', server='198.51.100.1'), self.tmp.name)
        self.assertEqual(modes['vless'][0][0]['server'], '198.51.100.1')
        modes, _ = lan_poc.build_modes([VLESS, SSH], {}, self.cfg, Args(mode='ssh'), self.tmp.name)
        self.assertNotIn('detour', modes['ssh'][0][0])

    def test_missing_pieces_are_reported_not_fatal(self):
        modes, miss = lan_poc.build_modes([], {}, self.cfg, Args(mode='relay'), self.tmp.name)
        self.assertEqual(modes, {})
        self.assertIn('relay:r1', miss)

    def test_print_config_masks_and_needs_no_singbox(self):
        d = self.tmp.name
        ch = os.path.join(d, 'channel.json')
        with open(ch, 'w') as f:
            json.dump({'outbounds': [VLESS]}, f)
        self.cfg['transport']['channelPath'] = ch
        cfg = os.path.join(d, 'config.json')
        with open(cfg, 'w') as f:
            json.dump(self.cfg, f)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            rc = lan_poc.main(['--settings', cfg, '--print-config', '--mode', 'entry'])
        self.assertEqual(rc, 0)
        for secret in ('HY2-SECRET', 'OBFS-SECRET', '/WS-SECRET', 'UUID-SECRET'):
            self.assertNotIn(secret, out.getvalue())
        self.assertIn('"final": "hy2-rd-entry"', out.getvalue())


if __name__ == '__main__':
    unittest.main()
