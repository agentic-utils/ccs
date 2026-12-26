#!/usr/bin/env python3
"""Practice agents. Only the boxed ps gives them an agent's process name."""
import json
import os
from pathlib import Path
import sys
from datetime import datetime, timezone
import uuid


def append(path, **record):
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("a") as stream:
        print(json.dumps(record, separators=(",", ":")), file=stream)


def stage(home, agent, sid, kind, prompt):
    stamp = datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
    name = f"{agent}-{kind}"
    root = home / ".gemini/antigravity-cli"
    if agent == "agy":
        path = root / "brain" / sid / ".system_generated/logs/transcript.jsonl"
        append(root / "history.jsonl", conversationId=sid, workspace=os.getcwd())
    else:
        root = home / ".codex"
        path = root / "sessions" / stamp[:10].replace("-", "/") / f"rollout-{stamp[:19].replace(':', '-')}-{sid}.jsonl"
        append(root / "session_index.jsonl", id=sid, thread_name=name, updated_at=stamp)
        append(path, timestamp=stamp, type="session_meta", payload=dict(id=sid, cwd=os.getcwd(), source="cli", timestamp=stamp))

    def turn(text, state):
        at = datetime.now(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
        reply = "The export now includes the date."
        if state == "question":
            reply = "Should I include archived rows?"
        elif state in ("busy", "long"):
            reply = "Checking the export. " + ("Reading another batch of rows. " * 300 if state == "long" else "")
        if agent == "agy":
            append(path, type="USER_INPUT", content=text, created_at=at, status="DONE")
            calls = []
            if state == "question":
                calls = [dict(name="ask_question", args=dict(question=reply))]
            elif state in ("busy", "long"):
                calls = [dict(name="view_file", args=dict(path="export.csv"))]
            append(path, type="PLANNER_RESPONSE", created_at=at, content=reply, status="DONE", tool_calls=calls)
        else:
            def event(tag, **data):
                append(path, type="event_msg", timestamp=at, payload=dict(type=tag, **data))
            event("task_started", turn_id=str(uuid.uuid4()))
            event("user_message", message=text)
            for role, content, block in (("user", text, "input_text"), ("assistant", reply, "output_text")):
                append(path, type="response_item", timestamp=at, payload=dict(type="message", role=role,
                       content=[dict(type=block, text=content)]))
            event("agent_message", message=reply)
            if state in ("busy", "long"):
                append(path, type="response_item", timestamp=at, payload=dict(type="function_call",
                       name="exec_command", call_id="read", arguments=json.dumps(dict(cmd="head export.csv"))))
            if state == "question":
                append(path, type="response_item", timestamp=at, payload=dict(type="function_call",
                       name="request_user_input", call_id="choice", arguments=json.dumps(dict(
                           questions=[dict(id="archive", header="Rows", question=reply, options=[dict(label=x, description=x) for x in ("Yes", "No")])]))))
            elif state not in ("busy", "long"):
                event("task_complete", last_agent_message=reply)
        return reply

    return path, turn, turn(prompt, kind)


if __name__ == "__main__":
    agent, _, sid, kind = sys.argv[1:5]
    agent = {"atlas": "codex", "orbit": "agy"}[agent]
    prompt = f"agy-{kind}" if agent == "agy" else "Add a date to the export."
    _, turn, answer = stage(Path.home(), agent, sid, kind, prompt)
    print(agent, kind, prompt, answer, sep="\n")
    for line in sys.stdin:
        print(turn(line.strip(), "finished"))
