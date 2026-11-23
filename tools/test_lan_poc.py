"""Тест сборки конфига и маскировки lan_poc.py: без сети и без sing-box."""
import contextlib, io, json, os, socket, stat, sys, tempfile, unittest
from unittest import mock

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
    def script(self, name, body):
        path = os.path.join(self.tmp.name, name)
        with open(path, 'w') as f:
            f.write('#!/usr/bin/env python3\n' + body)
        os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR)
        return path

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        d = self.tmp.name
        os.makedirs(os.path.join(d, 'secrets', 'entries'))
        with open(os.path.join(d, 'secrets', 'entries', 'rd-entry.json'), 'w') as f:
            json.dump(dict(ENTRY, domain='cdn.example'), f)
        # подставной ssh: печатает вывод `ssh -G` и пишет свои аргументы в файл
        self.argfile = os.path.join(d, 'ssh-args.txt')
        self.ssh = self.script('ssh', "import sys\nopen(%r, 'w').write(' '.join(sys.argv[1:]))\nprint('user hopper\\nhostname 192.0.2.9\\nport 2222\\nidentityfile %%d/k1\\nidentityfile k2\\nuserknownhostsfile \"/home/A B/known_hosts\" /other')\n" % self.argfile)
        self.kgfile = os.path.join(d, 'keygen-args.txt')
        self.script('ssh-keygen', "import sys\nopen(%r, 'w').write(' '.join(sys.argv[1:]))\nprint('[192.0.2.9]:2222 ssh-ed25519 KEYDATA')\n" % self.kgfile)
        self.prof = {'sshExecutable': self.ssh, 'serverAddress': '203.0.113.1', 'configPath': os.path.join(d, 'ssh.conf'),
                     'knownHostsPath': os.path.join(d, 'known_hosts')}
        self.cfg = {'transport': {'cacheRoot': d, 'entries': [{'name': 'rd-entry'}], 'relays': [{'name': 'r1', 'host': '192.0.2.5', 'port': 8443}],
                                  'hops': [{'name': 'h1', 'ssh': 'hopper@192.0.2.9:2222', 'keyFile': os.path.join(d, 'key'), 'hostKey': 'ssh-ed25519 BBBB'}]}}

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
        modes, miss = lan_poc.build_modes([VLESS, SSH], self.prof, self.cfg, Args(), self.tmp.name)
        self.assertEqual(miss, {})
        self.assertEqual(sorted(modes), sorted(['entry:rd-entry/' + k for k in ('hy2', 'hy2obfs', 'tuic', 'trojan', 'reality', 'shadowtls', 'ws-direct', 'ws-cdn')]
                                              + ['relay:r1', 'hop:h1']))
        outs, final = modes['relay:r1']
        self.assertEqual((outs[0]['server'], outs[0]['server_port'], final), ('192.0.2.5', 8443, 'vless-relay-r1'))
        outs, final = modes['hop:h1']
        self.assertEqual((outs[0]['server'], outs[0]['server_port'], outs[0]['user']), ('192.0.2.9', 2222, 'hopper'))
        self.assertEqual(outs[0]['host_key'], ['ssh-ed25519 BBBB'])  # строковый hostKey не разбивается на символы
        self.assertEqual((outs[1]['detour'], outs[1]['server'], final), ('hop-h1', '203.0.113.1', 'vless-sshhop-h1'))
        self.assertEqual(outs[0]['host_key_algorithms'], ['ssh-ed25519'])
        self.assertEqual(modes['entry:rd-entry/ws-cdn'][0][0]['server'], 'cdn.example')
        self.assertEqual([o['tag'] for o in modes['entry:rd-entry/shadowtls'][0]], ['stls-rd-entry', 'shadowtls-rd-entry'])

    def test_kinds_filter_and_direct_modes_only_when_explicit(self):
        modes, _ = lan_poc.build_modes([VLESS], {}, self.cfg, Args(mode='entry', kinds=['reality']), self.tmp.name)
        self.assertEqual(list(modes), ['entry:rd-entry/reality'])
        modes, _ = lan_poc.build_modes([VLESS, SSH], {}, self.cfg, Args(mode='vless', server='198.51.100.1'), self.tmp.name)
        self.assertEqual(modes['vless'][0][0]['server'], '198.51.100.1')
        modes, _ = lan_poc.build_modes([VLESS, SSH], {}, self.cfg, Args(mode='ssh'), self.tmp.name)
        self.assertNotIn('detour', modes['ssh'][0][0])

    def test_missing_pieces_are_reported_not_fatal(self):
        modes, miss = lan_poc.build_modes([], self.prof, self.cfg, Args(mode='relay'), self.tmp.name)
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


    def test_hop_goes_through_ssh_dash_G(self):
        modes, miss = lan_poc.build_modes([VLESS], self.prof, self.cfg, Args(mode='hop'), self.tmp.name)
        self.assertEqual(miss, {})
        with open(self.argfile) as f:
            args = f.read()
        for part in ('-n -G', '-l hopper', '-p 2222', '-i ' + os.path.join(self.tmp.name, 'key'), 'IdentitiesOnly=yes', ' 192.0.2.9'):
            self.assertIn(part, args)
        self.assertTrue(modes['hop:h1'][0][0]['private_key_path'].endswith('key'))  # keyFile важнее identityfile из ssh -G

    def test_saved_wizard_route_becomes_hop(self):
        self.cfg['transport']['hops'] = []
        self.cfg['wizard'] = {'serverRoute': {'used': 'hop', 'hop': {'ssh': 'hopper@192.0.2.9:2222', 'hostKey': ['ssh-ed25519 CCCC']}}}
        with mock.patch.object(lan_poc, 'hop_outbound', side_effect=lambda hop, prof, home: {'tag': 'hop-x', 'seen': hop}):
            modes, _ = lan_poc.build_modes([VLESS], self.prof, self.cfg, Args(mode='hop'), self.tmp.name)
        seen = modes['hop:wizard-server-route'][0][0]['seen']
        self.assertEqual((seen['configPath'], seen['knownHostsPath']), (self.prof['configPath'], os.path.join(self.tmp.name, 'known_hosts-hop')))

    def test_mask_hides_list_private_key_everywhere(self):
        ssh = {'type': 'ssh', 'private_key': ['-----BEGIN KEY-----', 'LINE-ONE-SECRET', 'LINE-TWO-SECRET'], 'password': {'a': 'NESTED-SECRET'}}
        found = set()
        text = json.dumps(lan_poc.mask(ssh, found))
        for secret in ('LINE-ONE-SECRET', 'LINE-TWO-SECRET', 'NESTED-SECRET'):
            self.assertNotIn(secret, text)
            self.assertIn(secret, found)

    @unittest.skipIf(os.name == 'nt', 'поддельный sing-box - скрипт с shebang')
    def test_long_secret_is_scrubbed_from_stderr_before_truncation(self):
        secret = 'Zq7' * 140  # 420 знаков: хвост в 300 знаков при обрезке до чистки уже не совпал бы с секретом целиком
        fake = self.script('sing-box', 'import sys\nsys.stderr.write("FATAL bad outbound " + %r + "\\n")\n' % secret)
        outs = [dict(VLESS, uuid=secret)]
        rows, started = lan_poc.run_mode('m', outs, 'v', fake, Args(targets=['192.0.2.1:22'], control='192.0.2.2:443', timeout=1))
        self.assertFalse(started)
        self.assertNotIn(secret[-60:], rows[0][4])
        self.assertIn('***', rows[0][4])

    def test_hop_known_hosts_path_with_spaces_is_kept_whole(self):
        hop = {'name': 'h2', 'ssh': 'hopper@192.0.2.9:2222', 'keyFile': os.path.join(self.tmp.name, 'key')}  # ни knownHostsPath, ни hostKey
        out = lan_poc.hop_outbound(hop, self.prof, self.tmp.name)
        self.assertEqual(out['host_key'], ['ssh-ed25519 KEYDATA'])
        with open(self.kgfile) as f:
            self.assertEqual(f.read(), '-F [192.0.2.9]:2222 -f /home/A B/known_hosts')

    def test_short_secrets_are_scrubbed_as_whole_tokens(self):
        found = set()
        text = json.dumps(lan_poc.mask({'type': 'vless', 'tls': {'reality': {'short_id': 'a7'}}, 'password': 'pw'}, found))
        self.assertEqual(found, {'a7', 'pw'})
        self.assertNotIn('a7', text)
        self.assertEqual(lan_poc.scrub('short_id a7, pw=pw; data a7x pwd ba7', found), 'short_id ***, ***=***; data a7x pwd ba7')


class FakeSock:
    """Подставной сокет с заготовленными порциями (фрагментация); дальше - конец потока."""
    def __init__(self, chunks):
        self.chunks = list(chunks)

    def settimeout(self, t):
        pass

    def recv(self, n):
        return self.chunks.pop(0) if self.chunks else b''


class Conn:
    """Подставной сокет: отдаёт заготовленные байты, затем конец потока или socket.timeout (цель молчит) - без реальных ожиданий."""
    def __init__(self, data=b'', silent=False):
        self.data, self.silent = data, silent

    def settimeout(self, t):
        pass

    def sendall(self, b):
        pass

    def close(self):
        pass

    def recv(self, n):
        if not self.data and self.silent:
            raise socket.timeout()
        chunk, self.data = self.data[:n], self.data[n:]
        return chunk


SOCKS_OK = b'\x05\x00' + b'\x05\x00\x00\x01' + b'\x00' * 6  # ответ на приветствие + успех CONNECT


def probe(port, after=b'', silent=False, reply=0):
    conn = Conn(b'\x05\x00' + b'\x05' + bytes([reply]) + b'\x00\x01' + b'\x00' * 6 + after, silent)
    with mock.patch.object(socket, 'create_connection', return_value=conn):
        return lan_poc.check(1, '192.0.2.1:%d' % port, 3)


def probe_tls(after, no_events=False):
    """TLS поверх настоящей пары сокетов; no_events - select ничего не сообщает (цель молчит), без реального ожидания."""
    a, b = socket.socketpair()
    try:
        b.sendall(SOCKS_OK + after)
        with mock.patch.object(socket, 'create_connection', return_value=a), \
                mock.patch.object(lan_poc.select, 'select', return_value=([], [], [])) if no_events else contextlib.nullcontext():
            return lan_poc.check(1, '192.0.2.1:443', 3)
    finally:
        b.close()


class CheckTest(unittest.TestCase):
    def test_banner_is_accumulated_across_fragments(self):
        got = lan_poc.recv_until(FakeSock([b'S', b'SH-2.0-X\r', b'\n']), float('inf'), lambda b: b'\n' in b)
        self.assertEqual(got, b'SSH-2.0-X\r\n')

    def test_socks_reply_does_not_swallow_target_data(self):
        conn = Conn(b'\x05\x00\x00\x01SSH-')
        self.assertEqual(lan_poc.recvn(conn, 4, float('inf')), b'\x05\x00\x00\x01')
        self.assertEqual(conn.data, b'SSH-')

    def test_recv_stops_at_eof_and_at_deadline(self):
        self.assertEqual(lan_poc.recv_until(FakeSock([b'SS']), float('inf'), lambda b: b'\n' in b), b'SS')
        with self.assertRaises(socket.timeout):
            lan_poc.recv_until(FakeSock([b'x']), 0, lambda b: False)  # срок уже прошёл

    def test_ssh_banner_ok_and_garbage_fails(self):
        self.assertEqual(probe(22, b'SSH-2.0-OpenSSH_9\r\n')[0], True)
        self.assertEqual(probe(22, b'HELLO\n')[0], False)

    def test_http_needs_http_answer(self):
        self.assertEqual(probe(8090, b'HTTP/1.0 200 OK\r\n\r\n')[0], True)
        self.assertEqual(probe(8090, b'<html>\n')[0], False)
        self.assertEqual(probe(8090)[0], False)  # соединение закрыто без ответа

    def test_connect_without_answer_is_never_ok(self):
        for port in (8090, 22):  # SOCKS-успех есть, цель молчит: socket.timeout отдаётся сразу - только FAIL, не OK
            res = probe(port, silent=True)
            self.assertEqual((res[0], res[2]), (False, 'таймаут (ответ цели)'), port)
        res = probe_tls(b'', no_events=True)
        self.assertEqual((res[0], res[2]), (False, 'таймаут (ответ цели)'))

    def test_unknown_protocol_is_unconfirmed_not_ok(self):
        self.assertIsNone(probe(9999)[0])

    def test_tls_garbage_and_socks_error_fail(self):
        self.assertEqual(probe_tls(b'garbage-not-tls\n' * 10)[0], False)
        res = probe(22, reply=5)
        self.assertEqual((res[0], res[2]), (False, 'отказ в соединении'))


if __name__ == '__main__':
    unittest.main()
