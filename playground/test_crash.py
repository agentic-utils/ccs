import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import play


class RecoveryTest(unittest.TestCase):
    def test_wait_for_this_host(self):
        with tempfile.TemporaryDirectory() as home, patch.object(play, "HOME", home):
            self.assertFalse(play.recorded(12))
            record = Path(home, "Library/Caches/ccs/open-sessions.json")
            record.parent.mkdir(parents=True)
            record.write_text(json.dumps({"procs": {"a": {"host": {"pid": 12}}}}))
            self.assertFalse(play.recorded(13))
            self.assertTrue(play.recorded(12))

    def test_account_slots(self):
        with tempfile.TemporaryDirectory() as home, patch.object(play, "HOME", home), patch.object(play, "BIN", home):
            play.accounts()
            root = Path(home, ".claude-swap-backup")
            slots = json.loads((root / "sequence.json").read_text())["accounts"]
            self.assertEqual(set(slots), {"1", "2"})
            for n, slot in slots.items():
                profile = root / "sessions" / (n + "-" + slot["email"])
                self.assertTrue((profile / ".claude.json").exists())
