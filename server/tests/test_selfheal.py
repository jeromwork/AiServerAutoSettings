import os
import subprocess
import tempfile
import unittest
from pathlib import Path

M = Path(__file__).resolve().parents[1] / 'multiuser'
WD = str(M / 'templates' / 'mutagen-watchdog.sh')


def run_wd(line, preset=None, rc=0):
    """Запуск сторожа с поддельным mutagen; возвращает (каталог состояния, журнал вызовов)."""
    with tempfile.TemporaryDirectory() as d:
        bin_ = Path(d, 'bin'); bin_.mkdir()
        calls = Path(d, 'calls')
        Path(bin_, 'mutagen').write_text('#!/bin/sh\necho "$@" >> %s\nif [ "$2" = list ]; then printf "%%s\\n" %r; exit %d; fi\n' % (calls, line, rc))
        Path(bin_, 'systemctl').write_text('#!/bin/sh\necho "systemctl $@" >> %s\n' % calls)
        for f in bin_.iterdir():
            f.chmod(0o755)
        st = Path(d, 'state', 'mutagen-watchdog'); st.mkdir(parents=True)
        for k, v in (preset or {}).items():
            (st / k).write_text(str(v))
        env = dict(os.environ, PATH='%s:%s' % (bin_, os.environ['PATH']), XDG_STATE_HOME=str(Path(d, 'state')), HOME=d)
        subprocess.run(['bash', WD], env=env, check=True, timeout=30)
        return calls.read_text() if calls.exists() else ''


class Watchdog(unittest.TestCase):
    OLD = 10 ** 6  # давно

    def test_syntax(self):
        for f in (WD, str(M / 'ra-selfheal-apply'), str(M / 'ra-new-user')):
            subprocess.run(['bash', '-n', f], check=True)

    def test_new_user_calls_selfheal(self):
        self.assertIn('ra-selfheal-apply', (M / 'ra-new-user').read_text())

    def test_watching_does_nothing(self):
        c = run_wd('sync_A|n|Watching||0|false')
        self.assertNotIn('resume', c)
        self.assertNotIn('systemctl', c)

    def test_connecting_just_started_does_nothing(self):
        c = run_wd('sync_A|n|ConnectingAlpha|ssh: timeout|0|false')
        self.assertNotIn('resume', c)

    def test_connecting_long_resumes(self):
        c = run_wd('sync_A|n|ConnectingAlpha|x|0|false', {'bad.sync_A': 1})
        self.assertIn('sync resume sync_A', c)

    def test_connecting_very_long_restarts_daemon(self):
        c = run_wd('sync_A|n|ConnectingAlpha|x|0|false', {'bad.sync_A': 1})
        self.assertIn('systemctl --user restart mutagen.service', c)

    def test_halted_never_resumed(self):
        c = run_wd('sync_A|n|HaltedOnRootEmptied||0|false', {'bad.sync_A': 1})
        self.assertNotIn('resume', c)
        self.assertNotIn('systemctl', c)

    def test_daemon_down_long_restarts(self):
        c = run_wd('boom', {'bad.daemon': 1}, rc=1)
        self.assertIn('systemctl --user restart mutagen.service', c)


if __name__ == '__main__':
    unittest.main()
