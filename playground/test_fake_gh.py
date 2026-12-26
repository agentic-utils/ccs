import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime


class PracticeMerge(unittest.TestCase):
    def test_clean_merge_records_time(self):
        with tempfile.TemporaryDirectory() as home:
            (Path(home) / "logs").mkdir()
            db = Path(home) / "prs.json"
            db.write_text(json.dumps({"example/demo#1": {"state": "OPEN", "merge": "CLEAN", "draft": False}}))
            subprocess.run(
                [sys.executable, Path(__file__).with_name("fake_gh.py"), "pr", "merge", "1", "-R", "example/demo"],
                env=dict(os.environ, HOME=home), check=True,
            )
            pr = json.loads(db.read_text())["example/demo#1"]
            self.assertEqual(pr["state"], "MERGED")
            datetime.strptime(pr["merged"], "%Y-%m-%dT%H:%M:%SZ")
