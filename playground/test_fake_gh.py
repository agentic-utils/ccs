import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


class MergeTest(unittest.TestCase):
    def test_clean_merge(self):
        with tempfile.TemporaryDirectory() as home:
            db = Path(home, "prs.json")
            Path(home, "logs").mkdir()
            key = "example/demo#1"
            db.write_text(json.dumps({key: dict(state="OPEN", merge="CLEAN", draft=False)}))
            subprocess.run(
                [sys.executable, Path(__file__).with_name("fake_gh.py"),
                 "pr", "merge", "1", "-R", "example/demo"],
                env=dict(os.environ, HOME=home), check=True,
            )
            pr = json.loads(db.read_text())[key]
            self.assertEqual(pr["state"], "MERGED")
            self.assertRegex(pr["merged"], r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$")
