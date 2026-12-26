from pathlib import Path
import tempfile
import unittest
import json
import uuid
from fake_agent import stage


class AgentTest(unittest.TestCase):
    def test_question_then_finish(self):
        for agent in ("codex", "agy"):
            with tempfile.TemporaryDirectory() as home:
                path, turn, _ = stage(Path(home), agent, str(uuid.uuid4()), "question", "Export rows")
                self.assertIn("question", path.read_text())
                turn("yes", "finished")
                last = json.loads(path.read_text().splitlines()[-1])
                if agent == "agy":
                    self.assertEqual(last["tool_calls"], [])
                else:
                    self.assertEqual(last["payload"]["type"], "task_complete")

    def test_launch_metadata(self):
        import sqlite3
        for agent in ("codex", "agy"):
            with tempfile.TemporaryDirectory() as home:
                root = Path(home)
                folder = root / "Library/Caches/ccs/launch/report"
                folder.mkdir(parents=True)
                path, _, _ = stage(root, agent, str(uuid.uuid4()), "finished", "Check rows", folder)
                self.assertIn("Check rows", path.read_text())
                if agent == "codex":
                    meta = json.loads(path.read_text().splitlines()[0])
                    self.assertEqual(meta["payload"]["runtime_workspace_roots"], [str(folder)])
                else:
                    db = sqlite3.connect(root / ".gemini/antigravity-cli/conversation_summaries.db")
                    self.assertEqual(db.execute("select title from conversation_summaries").fetchone(), ("report",))
                    db.close()
