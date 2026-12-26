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

    def test_outage_and_other_merger(self):
        with tempfile.TemporaryDirectory() as home:
            root = Path(home)
            (root / "logs").mkdir()
            db = root / "prs.json"
            db.write_text('{"example/web#214":{"state":"OPEN"}}')

            def gh(*args):
                return subprocess.run([sys.executable, Path(__file__).with_name("fake_gh.py"), *args],
                                      env=dict(os.environ, HOME=home), capture_output=True, text=True)

            for until, reason in (("offline", "connecting"), ("9999999999", "secondary rate limit")):
                (root / "outage").write_text(until)
                self.assertIn(reason, gh("api", "user").stderr)
            (root / "outage").write_text("1")
            self.assertEqual(gh("api", "user").returncode, 0)
            self.assertEqual(gh("practice-merge", "example/web#214").returncode, 0)
            self.assertEqual(json.loads(db.read_text())["example/web#214"]["merged_by"], "demo-reviewer")
