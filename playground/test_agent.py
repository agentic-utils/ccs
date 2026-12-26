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
