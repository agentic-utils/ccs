#!/usr/bin/env python3
"""A stand-in `claude` for the ccs playground: keeps a transcript and a session
file as Claude Code does, takes typed messages, works for a while, answers,
asks questions and permission through the real `ccs hook permission`. No model,
no network."""
import json, os, random, re, select, signal, socket, subprocess, sys, termios, threading, time, tty, uuid
from datetime import datetime, timezone

HOME = os.environ["HOME"]
PROJECTS = os.path.join(HOME, ".claude", "projects")
MODEL = "claude-opus-5-5"
iso = lambda at=None: datetime.fromtimestamp(at or time.time(), timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")
VALUED = {"--resume", "-r", "--session-id", "--name", "-n", "--model", "--permission-mode", "--settings", "--append-system-prompt",
          "--mcp-config", "--effort", "--add-dir", "--allowedTools", "--agent"}


def log(*a):
    with open(os.path.join(HOME, "logs", "claude.log"), "a") as f:
        print(iso(), os.getpid(), *a, file=f)


class Claude:
    def __init__(self, argv):
        if argv[:1] in (["--version"], ["-v"]):
            print("2.1.358 (Claude Code)")
            sys.exit(0)
        if argv[:1] in (["mcp"], ["agents"], ["plugin"], ["auth"]):
            log("subcommand", argv)
            sys.exit(0)
        log("start", argv, os.getcwd())
        opts, rest, i = {}, [], 0
        while i < len(argv):
            a = argv[i]
            if a in VALUED and i + 1 < len(argv):
                opts[a.replace("-r", "--resume") if a == "-r" else "--name" if a == "-n" else a] = argv[i + 1]
                i += 1
            elif a.startswith("--") and "=" in a:
                k, v = a.split("=", 1)
                opts[k] = v
            elif a.startswith("-"):
                opts[a] = True
            else:
                rest.append(a)
            i += 1
        self.cwd = os.getcwd()
        self.sid = opts.get("--resume") or opts.get("--session-id") or str(uuid.uuid4())
        if opts.get("--fork-session"):
            old, self.sid = self.sid, str(uuid.uuid4())
        d = os.path.join(PROJECTS, re.sub(r"[/ .]", "-", self.cwd))
        self.path = os.path.join(d, self.sid + ".jsonl")
        for root, _, fs in os.walk(PROJECTS):
            if self.sid + ".jsonl" in fs:
                self.path = os.path.join(root, self.sid + ".jsonl")
        os.makedirs(os.path.dirname(self.path), exist_ok=True)
        self.name = opts.get("--name") or ""
        self.screen, self.draft, self.queue, self.plan = [], "", [], []
        self.menu = None  # {"kind","tool","input","rows","i","q","answers","proc"}
        self.status, self.since, self.began, self.back = "idle", time.time(), 0, 0
        self.waiting_for = None
        if os.path.exists(self.path):
            for l in open(self.path):
                try:
                    j = json.loads(l)
                except ValueError:
                    continue
                if j.get("type") in ("custom-title", "ai-title") and not opts.get("--name"):
                    self.name = j.get("customTitle") or j.get("aiTitle") or self.name
                c = (j.get("message") or {}).get("content")
                if isinstance(c, str):
                    self.screen.append("❯ " + c[:300])
                for b in c if isinstance(c, list) else []:
                    if b.get("type") == "text":
                        self.screen.append("⏺ " + b["text"][:1500])
                    elif b.get("type") == "tool_use":
                        self.screen.append(f"⏺ {b['name']}({json.dumps(b['input'])[:70]})")
        elif self.name:
            self.write({"type": "custom-title", "customTitle": self.name})
        self.started = subprocess.check_output(["ps", "-o", "lstart=", "-p", str(os.getpid())], text=True,
                                               env={**os.environ, "TZ": "UTC", "LC_ALL": "C"}).strip()
        self.listener = socket.socket(socket.AF_UNIX)
        self.listener.bind(os.path.join(HOME, "t", f"{os.getpid()}.sock"))
        self.listener.listen()
        self.sfile = os.path.join(os.environ.get("CLAUDE_CONFIG_DIR", os.path.join(HOME, ".claude")), "sessions", f"{os.getpid()}.json")
        self.inbox = os.path.join(HOME, "inbox", self.sid)
        os.makedirs(self.inbox, exist_ok=True)
        self.save()
        if rest:
            self.message(rest[-1])

    # --- files Claude Code would write
    def write(self, j):
        j = {**j, "sessionId": self.sid}
        if j["type"] not in ("custom-title", "ai-title"):
            j.setdefault("timestamp", iso(time.time() - self.back))
        with open(self.path, "a") as f:
            f.write(json.dumps(j) + "\n")

    def save(self):
        d = {"pid": os.getpid(), "sessionId": self.sid, "cwd": self.cwd, "startedAt": int(self.since * 1000), "procStart": self.started,
             "version": "2.1.358", "kind": "interactive", "entrypoint": "cli", "name": self.name, "status": self.status,
             "updatedAt": int(time.time() * 1000), "statusUpdatedAt": int(self.since * 1000)}
        d["messagingSocketPath"] = self.listener.getsockname()
        if self.waiting_for:
            d["waitingFor"] = self.waiting_for
        with open(self.sfile + ".tmp", "w") as f:
            json.dump(d, f)
        os.replace(self.sfile + ".tmp", self.sfile)

    def set(self, status, waiting_for=None, since=None):
        self.status, self.waiting_for, self.since = status, waiting_for, since or time.time()
        self.save()

    def user(self, text):
        self.write({"type": "user", "cwd": self.cwd, "entrypoint": "cli", "uuid": str(uuid.uuid4()), "version": "2.1.358",
                    "message": {"role": "user", "content": text}})
        self.screen.append("❯ " + text)

    def assistant(self, blocks, **extra):
        real = not extra.get("isApiErrorMessage")  # Claude Code's own error lines carry no usage or model
        self.write({"type": "assistant", "cwd": self.cwd, "uuid": str(uuid.uuid4()), "version": "2.1.358", **extra,
                    "message": {"id": "msg_" + uuid.uuid4().hex[:12], "role": "assistant", "model": MODEL if real else "<synthetic>", "content": blocks,
                                "usage": {k: v * real for k, v in {"input_tokens": 6, "cache_read_input_tokens": 60000, "cache_creation_input_tokens": 3000, "output_tokens": 300}.items()}}})
        for b in blocks:
            self.screen.append("⏺ " + (b["text"] if b["type"] == "text" else f"{b['name']}({json.dumps(b['input'])[:70]})"))

    def tool(self, name, inp):
        self.last_tool = "toolu_" + uuid.uuid4().hex[:12]
        self.assistant([{"type": "tool_use", "id": self.last_tool, "name": name, "input": inp}])

    def result(self, text, error=False):
        self.write({"type": "user", "cwd": self.cwd, "uuid": str(uuid.uuid4()), "message": {"role": "user", "content": [
            {"type": "tool_result", "tool_use_id": self.last_tool, "content": text, "is_error": error}]}})

    # --- turns
    def message(self, text):
        text = text.strip()
        if not text:
            return
        log("message", self.name, repr(text[:200]), self.status)
        if text in ("/exit", "/quit"):
            self.quit()
        if text.startswith("/rename "):
            self.name = text[8:].strip()
            self.write({"type": "custom-title", "customTitle": self.name})
            self.screen.append("❯ " + text + "\n  ⎿ Session renamed")
            return self.save()
        if text.startswith("!"):
            out = subprocess.run(["/bin/sh", "-c", text[1:]], capture_output=True, text=True, cwd=self.cwd)
            self.user(f"<bash-input>{text[1:]}</bash-input>")
            self.user(f"<bash-stdout>{out.stdout[-4000:]}</bash-stdout><bash-stderr>{out.stderr[-2000:]}</bash-stderr>")
            return
        if self.status != "idle":
            self.queue.append(text)
            self.write({"type": "queue-operation", "operation": "enqueue", "content": text})
            return
        self.user(text)
        self.begin(text)

    def begin(self, text, plan=None):
        self.began = time.time()
        self.set("busy")
        self.plan = plan or self.plan_for(text)
        self.due = time.time() + self.plan[0][0]

    def plan_for(self, text):
        if text.startswith("<cross-session-message") and "(notice " in text:
            return [(1, "say", "The example change is ready. Check the tests before merging."), (0, "end")]
        first = re.sub(r"\s+", " ", text)[:140]
        cmd = random.choice(["git log --oneline -20", "npm test -- --watch=false", "pytest -q", "rg -n retry src", "make lint"])
        return [(3, "tool", "Bash", {"command": cmd, "description": "Look before changing anything"}), (6, "result", "ok"),
                (3, "tool", "Read", {"file_path": self.cwd + "/README.md"}), (4, "result", "# readme"),
                (4, "say", f"Done. You asked: “{first}”\n\n- checked the current behaviour first\n- made the change and ran the tests, all passing\n\nNothing else needs you."),
                (0, "end")]

    def step(self):
        if self.status != "busy" or not self.plan or time.time() < self.due:
            return False
        _, kind, *a = self.plan.pop(0)
        if kind == "tool":
            self.tool(*a)
        elif kind == "result":
            self.result(*a)
            for t in self.queue:  # as Claude Code: a queued message goes in between two steps
                self.write({"type": "queue-operation", "operation": "remove", "content": t, "reason": "mid-turn"})
                self.write({"type": "attachment", "cwd": self.cwd, "uuid": str(uuid.uuid4()),
                            "attachment": {"type": "queued_command", "prompt": t, "commandMode": "prompt"}})
                self.screen.append("❯ " + t)
                self.plan = [(3, "say", f"Noted, changing course: “{t[:120]}”")] + self.plan
            self.queue = []
        elif kind == "say":
            self.assistant([{"type": "text", "text": a[0]}])
        elif kind == "ask":
            self.ask(a[0])
        elif kind == "perm":
            self.permission(*a)
        elif kind == "error":
            self.assistant([{"type": "text", "text": a[0]}], isApiErrorMessage=True, error="server_error")
            self.set("idle")
            self.plan = []
        elif kind == "end":
            self.write({"type": "system", "subtype": "turn_duration", "durationMs": int((time.time() - self.began) * 1000)})
            self.set("idle")
            q, self.queue = self.queue, []
            for t in q:
                self.write({"type": "queue-operation", "operation": "dequeue", "content": t})
                self.user(t)
            if q:
                self.begin(q[-1])
        if self.plan:
            self.due = time.time() + self.plan[0][0]
        return True

    def interrupt(self):
        if self.menu:
            return self.answered(None)
        if self.status == "busy":
            log("interrupted", self.name)
            self.plan = []
            self.write({"type": "user", "cwd": self.cwd, "uuid": str(uuid.uuid4()),
                        "message": {"role": "user", "content": [{"type": "text", "text": "[Request interrupted by user]"}]}})
            if self.queue:  # as Claude Code: queued messages go back to the input box
                self.draft, q = "\n".join(self.queue + ([self.draft] if self.draft else [])), self.queue
                self.queue = []
                self.write({"type": "queue-operation", "operation": "popAll", "content": "\n".join(q)})
            self.screen.append("  ⎿ Interrupted · What should Claude do instead?")
            self.set("idle")

    # --- questions and permission prompts, answered here or through ccs's hook
    def hook(self, tool, inp):
        req = json.dumps({"session_id": self.sid, "transcript_path": self.path, "cwd": self.cwd, "hook_event_name": "PermissionRequest",
                          "tool_name": tool, "tool_input": inp, **({"permission_suggestions": [{
                              "type": "addRules", "rules": [{"toolName": tool, "ruleContent": inp["command"].split()[0] + " *"}],
                              "behavior": "allow", "destination": "localSettings"}]} if "command" in inp else {})})
        p = subprocess.Popen(["ccs", "hook", "permission"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        menu = self.menu
        def wait():
            out, _ = p.communicate(req)
            log("hook answer", self.name, out.strip()[:1500], "rc", p.returncode)
            if out.strip() and self.menu is menu:
                menu["hooked"] = out
        threading.Thread(target=wait, daemon=True).start()
        menu["proc"] = p

    def ask(self, q):
        self.tool("AskUserQuestion", q)
        self.menu = {"kind": "ask", "tool": "AskUserQuestion", "input": q, "i": 0, "q": 0, "answers": {}}
        self.set("waiting", "input needed")
        self.hook("AskUserQuestion", q)

    def permission(self, command, why):
        self.tool("Bash", {"command": command, "description": why})
        self.menu = {"kind": "perm", "tool": "Bash", "input": {"command": command, "description": why}, "i": 0}
        self.set("waiting", "permission prompt")
        self.hook("Bash", self.menu["input"])

    def rows(self):
        m = self.menu
        if m["kind"] == "perm":
            return ["Yes", f"Yes, and don't ask again for {m['input']['command'].split()[0]} commands", "No, and tell Claude what to do differently (esc)"]
        return [o["label"] for o in m["input"]["questions"][m["q"]]["options"]]

    def pick(self, i):
        m = self.menu
        if i >= len(self.rows()):
            return
        if m["kind"] == "perm":
            return self.answered({"allow": i < 2})
        q = m["input"]["questions"][m["q"]]
        m["answers"][q["question"]] = q["options"][i]["label"]
        m["q"], m["i"] = m["q"] + 1, 0
        if m["q"] >= len(m["input"]["questions"]):
            self.answered({"answers": m["answers"]})

    def hooked(self, out):
        try:
            d = json.loads(out)["hookSpecificOutput"]["decision"]
        except (ValueError, KeyError, TypeError):
            return
        if d.get("behavior") == "deny":
            return self.answered({"allow": False, "message": d.get("message", ""), "interrupt": d.get("interrupt")})
        ans = (d.get("updatedInput") or {})
        self.answered({"allow": True, "answers": ans.get("answers"), "annotations": ans.get("annotations")})

    def answered(self, a):
        m, self.menu = self.menu, None
        log("answered", self.name, json.dumps(a))
        if m["proc"].poll() is None:
            m["proc"].terminate()
        if a is None or (m["kind"] == "ask" and not a.get("answers") and not a.get("allow", True)):
            self.result("The user doesn't want to proceed with this tool use. " + ((a or {}).get("message") or ""), True)
            self.status = "busy"
            return self.interrupt()
        self.set("busy")
        if m["kind"] == "ask":
            got = a.get("answers") or {}
            self.result("User has answered your questions: " + ", ".join(f'"{k}"="{v}"' for k, v in got.items()))
            text = "Going with that:\n\n" + "\n".join(f"- {k} **{v}**" for k, v in got.items())
            self.plan = [(4, "say", text), (5, "tool", "Edit", {"file_path": self.cwd + "/src/app.ts", "old_string": "a", "new_string": "b"}),
                         (4, "result", "ok"), (4, "say", "Done, with your choices in. Tests pass."), (0, "end")]
        elif a["allow"]:
            self.result("done")
            self.plan = [(4, "say", f"Ran `{m['input']['command']}`; it worked. Carrying on."), (6, "say", "Finished. Nothing else needs you."), (0, "end")]
        else:
            self.result("The user doesn't want to proceed. " + (a.get("message") or ""), True)
            self.plan = [(3, "say", "Understood, I won't run that." + (f" You said: “{a['message']}”" if a.get("message") else "")), (0, "end")]
        self.due = time.time() + self.plan[0][0]

    # --- the directives play.py drops in: arrivals while you look elsewhere
    def directives(self):
        for f in sorted(os.listdir(self.inbox)):
            p = os.path.join(self.inbox, f)
            with open(p) as fh:
                d = json.load(fh)
            os.remove(p)
            if d.get("user"):
                self.user(d["user"])
            self.back = d.get("since", 0)  # its lines are stamped that long ago
            self.begin("", [tuple(s) for s in d["plan"]])
            if d.get("since"):  # stuck for a while already
                self.began = time.time() - d["since"]
                self.set(self.status, since=self.began)
            return True

    # --- the terminal
    def draw(self):
        w, h = os.get_terminal_size()
        out = []
        for s in self.screen[-40:]:
            for l in s.split("\n"):
                out += [l[i:i + w] for i in range(0, len(l), w)] or [""]
            out.append("")
        foot = []
        if self.menu:
            m = self.menu
            foot.append("─" * w)
            if m["kind"] == "perm":
                foot += [" Bash command", "", "   " + m["input"]["command"], "   " + m["input"]["description"], "", " Do you want to proceed?"]
            else:
                foot += [" " + m["input"]["questions"][m["q"]]["question"], ""]
            foot += [(" ❯ " if i == m["i"] else "   ") + f"{i + 1}. {r}" for i, r in enumerate(self.rows())]
            foot += ["", " Esc to cancel"]
        else:
            if self.status == "busy":
                foot += [f"✻ Working… ({int(time.time() - self.began)}s · esc to interrupt)", ""]
            foot += ["  " + q for q in self.queue]
            foot += ["─" * w, "❯ " + self.draft.replace("\n", "\n  "), "─" * w, "  ? for shortcuts"]
        body = out[-(h - len(foot) - 1):]
        sys.stdout.write("\x1b[?25l\x1b[H\x1b[2J" + "\r\n".join(body + foot))
        sys.stdout.flush()

    def quit(self, *_):
        try:
            os.remove(self.sfile)
            os.unlink(self.listener.getsockname())
        except OSError:
            pass
        log("exit", self.name)
        if self.menu and self.menu["proc"].poll() is None:
            self.menu["proc"].terminate()
        termios.tcsetattr(0, termios.TCSADRAIN, self.tio)
        os._exit(0)

    def keys(self, data):
        while data:
            if data.startswith("\x1b[200~"):
                body, _, data = data[6:].partition("\x1b[201~")
                self.draft += body
            elif m := re.match(r"\x1b\[([ABCD])", data):
                if self.menu:
                    self.menu["i"] = max(0, min(len(self.rows()) - 1, self.menu["i"] + {"A": -1, "B": 1}.get(m[1], 0)))
                data = data[3:]
            elif data[0] == "\x1b":
                self.interrupt()
                data = data[1:] if len(data) == 1 or data[1] == "\x1b" else data[2:]
            elif data[0] == "\r":
                if self.menu:
                    self.pick(self.menu["i"])
                else:
                    t, self.draft = self.draft, ""
                    self.message(t)
                data = data[1:]
            elif self.menu and data[0].isdigit():
                self.pick(int(data[0]) - 1)
                data = data[1:]
            elif data[0] == "\x03":
                if self.draft:
                    self.draft = ""
                elif self.status == "busy":
                    self.interrupt()
                elif time.time() - getattr(self, "cc", 0) < 2:
                    self.quit()
                self.cc = time.time()
                data = data[1:]
            elif data[0] == "\x04":
                self.quit()
            elif data[0] == "\x15":
                self.draft, data = "", data[1:]
            elif data[0] in "\x7f\x08":
                self.draft, data = self.draft[:-1], data[1:]
            elif data[0] == "\n" or data[0] >= " ":
                self.draft, data = self.draft + data[0], data[1:]
            else:
                log("key", self.name, repr(data[0]))
                data = data[1:]

    def receive(self, peer):
        # Only accept wrapped messages. Bare input can be a shell command.
        peer.settimeout(1)
        try:
            with peer.makefile("rb") as stream:
                for _ in range(2):
                    packet = json.loads(stream.readline(1 << 20))
                    if packet.get("type") == "auth":
                        continue
                    text = packet["message"]["content"]
                    if packet.get("type") == "user" and text.startswith("<cross-session-message"):
                        self.message(text)
                        stream.read(1)  # wait for the sender to close its write side
                    return
        except (OSError, ValueError, AttributeError, KeyError, TypeError):
            return

    def run(self):
        self.tio = termios.tcgetattr(0)
        tty.setraw(0)
        sys.stdout.write("\x1b[?2004h")
        for s in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
            signal.signal(s, self.quit)
        signal.signal(signal.SIGWINCH, lambda *_: None)
        last = 0
        while True:
            try:
                r, _, _ = select.select([0, self.listener], [], [], 0.25)
            except InterruptedError:
                continue
            changed = False
            if self.listener in r:
                with self.listener.accept()[0] as peer:
                    self.receive(peer)
                changed = True
            if 0 in r:
                b = os.read(0, 65536)
                if not b:
                    self.quit()
                log("keys", self.name, repr(b[:120]))
                self.keys(b.decode("utf-8", "replace"))
                changed = True
            if self.menu and self.menu.get("hooked"):
                self.hooked(self.menu.pop("hooked"))
                changed = True
            changed |= bool(self.step())
            if self.status != "waiting":
                changed |= bool(self.directives())
            if changed or time.time() - last > (2 if self.status == "busy" else 30):
                self.draw()
                last = time.time()


if __name__ == "__main__":
    Claude(sys.argv[1:]).run()
