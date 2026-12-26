import os
import subprocess
import sys
import unittest

import play


@unittest.skipUnless(sys.platform == 'darwin' and os.environ.get('CCSPLAY') == 'playground', 'needs a dedicated Mac practice copy')
class TerminalTest(unittest.TestCase):
    def test_reused_terminal(self):
        os.makedirs(play.HOME, 0o700)
        self.addCleanup(subprocess.run, [sys.executable, 'play.py', '--copy', 'playground', 'down'])
        os.mkdir(os.path.dirname(play.INNER))
        master, slave = os.openpty()
        try:
            play.sandbox()
            with open(play.HOME + '/play.sb', 'a') as profile:
                profile.write(f'(deny file-read* file-write* (literal "{os.ttyname(slave)}"))\n')
        finally:
            os.close(slave)
            os.close(master)
        os.mkdir(play.BIN)
        os.symlink(play.tool('tmux'), play.BIN + '/tmux')
        play.start_server('-S', play.INNER, '-f', '/dev/null', 'new-session', '-d', 'sleep 5')
        play.tmux(play.INNER, 'new-window', '-d', 'sleep 5')
