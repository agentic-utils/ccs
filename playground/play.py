#!/usr/bin/env python3
"""A playground for ccs: a throwaway HOME with a few hundred made-up
conversations, about 20 live sessions in every state and 30 PRs, all in a
private tmux server inside a macOS sandbox that can't read or write your real
home, reach the network, signal your processes or run osascript, open,
launchctl, pbcopy or the real gh.

  play.py up [--ccs BIN] [--cols 150] [--rows 45] [--no-color] [--light] [--calm]
  play.py prove            check the isolation; exits 1 if any check fails
  play.py keys C-t y       press keys, one at a time (tmux names; text as is with -l)
  play.py look [out.png]   print the screen, or render it as an image too
  play.py run -- CMD...    run a command inside, as the user of that HOME
  play.py down             stop its tmux servers and delete the HOME

State is in /tmp/ccsplay (a short path: ccs's sockets have a length limit)."""
import argparse, json, os, random, re, shutil, subprocess, sys, time, uuid
from datetime import datetime, timedelta, timezone

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import content as C

if sys.argv[1:2] == ["--copy"]:  # play.py --copy 2 ...: the same as CCSPLAY=2, for a caller allowed only commands that start so
    os.environ["CCSPLAY"] = sys.argv[2]
    del sys.argv[1:3]
HOME = "/private/tmp/ccsplay" + os.environ.get("CCSPLAY", "")  # CCSPLAY=2: a second one beside it
BIN, LOGS = os.path.join(HOME, "bin"), os.path.join(HOME, "logs")
CFG = os.path.join(HOME, "Library", "Application Support", "ccs")
INNER, OUTER = os.path.join(HOME, "t", "in"), os.path.join(HOME, "t", "out")
REAL = os.path.expanduser("~")
iso = lambda d: d.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.000Z")
now = lambda: datetime.now(timezone.utc)
rnd = random.Random(7)


def tool(name):
    return shutil.which(name) or sys.exit(f"needs {name}")


def write(path, text, mode=0o644):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(text)
    os.chmod(path, mode)


def cwd_of(repo):
    return os.path.join(CFG, repo[1:]) if repo.startswith("@") else os.path.join(HOME, "code", repo)


# --- transcripts
def conv(repo, turns, title, ago, custom=False, prs=(), model="claude-opus-5-5", error=None):
    sid, cwd = str(uuid.UUID(int=rnd.getrandbits(128), version=4)), cwd_of(repo)
    os.makedirs(cwd, exist_ok=True)
    path = os.path.join(HOME, ".claude", "projects", re.sub(r"[/ .]", "-", cwd), sid + ".jsonl")
    t, lines = now() - ago - timedelta(minutes=2 * len(turns)), []
    base = lambda: {"sessionId": sid, "cwd": cwd, "timestamp": iso(t), "uuid": str(uuid.uuid4())}
    for i, (role, text) in enumerate(turns):
        t += timedelta(minutes=2)
        if role == "user":
            lines.append({"type": "user", "entrypoint": "cli", **base(), "message": {"role": "user", "content": text}})
            continue
        block = {"type": "tool_use", "id": "toolu_" + uuid.uuid4().hex[:12], "name": text[0], "input": text[1]} if role == "tool" else {"type": "text", "text": text}
        ctx = 20000 + 9000 * i
        lines.append({"type": "assistant", **base(), "message": {"id": "msg_" + uuid.uuid4().hex[:12], "role": "assistant", "model": model, "content": [block],
                      "usage": {"input_tokens": 6, "cache_read_input_tokens": ctx, "cache_creation_input_tokens": 2000, "output_tokens": 400}}})
        if role == "tool":
            lines.append({"type": "user", **base(), "message": {"role": "user", "content": [
                {"type": "tool_result", "tool_use_id": block["id"], "content": "ok"}]}})
        elif i == len(turns) - 1 or turns[i + 1][0] == "user":
            lines.append({"type": "system", "subtype": "turn_duration", "durationMs": rnd.randint(20, 400) * 1000, **base()})
    for u in prs:
        lines.append({"type": "pr-link", "prUrl": u, "sessionId": sid, "timestamp": iso(t)})
    lines.append({"type": "custom-title" if custom else "ai-title", "customTitle" if custom else "aiTitle": title, "sessionId": sid})
    write(path, "\n".join(json.dumps(l) for l in lines) + "\n")
    os.utime(path, ((now() - ago).timestamp(),) * 2)
    return sid


def history(heavy=False):
    """A few hundred old conversations, and the one to find again. Returns closed children by parent."""
    closed = {}
    for i in range(2299 if heavy else 300):
        repo, title, ask, reply = rnd.choice(C.OLD)
        f = {"svc": rnd.choice(C.SVC), "n": rnd.randint(1200, 98000)}
        fill = lambda s: s.replace("{svc}", f["svc"]).replace("{n}", str(f["n"]))
        turns = [("user", fill(ask))]
        for _ in range(rnd.randint(1, 5)):
            turns += [("tool", ("Bash", {"command": f"rg -n {f['svc']} src"})), ("tool", ("Read", {"file_path": f"src/{f['svc']}.py"}))]
        turns.append(("assistant", fill(reply)))
        if rnd.random() < 0.6:
            turns += [("user", rnd.choice(["great, open a PR", "does it work on the old version too?", "thanks, and add a test", "can you explain that more simply?"])),
                      ("assistant", rnd.choice(["Opened it, with a test for the case that failed.", "Yes, checked on both.", "In short: it asked for everything at once, and now it asks for a page at a time."]))]
        ago = timedelta(hours=rnd.uniform(5, 24 * 58))
        name = re.sub(r"[^a-z0-9]+", "-", fill(title).lower()).strip("-")
        parent = rnd.choice(["orchestrator", "web-orchestrator", "payments-orchestrator"]) if i < 24 else None
        if parent:
            ago = timedelta(hours=rnd.uniform(2, 90))
        sid = conv(repo, turns, name if parent else fill(title), ago, custom=bool(parent))
        if heavy and not i:
            project = re.sub(r"[/ .]", "-", cwd_of(repo))
            with open(os.path.join(HOME, ".claude", "projects", project, sid + ".jsonl"), "a") as f:
                row = json.dumps({"type": "progress", "sessionId": sid, "data": {"output": "batch " * 10000}}) + "\n"
                for _ in range(3600):
                    f.write(row)
        if parent:
            closed[name] = (sid, parent)
    repo, title, turns = C.NEEDLE
    conv(repo, turns, title, timedelta(days=8, hours=3))
    return closed


def write_decisions(ids):
    """The record ^T D shows, a file a month."""
    months = {}
    for i, d in enumerate(C.decisions()):
        hours, name = d.pop("ago"), d.pop("session")
        at = now() - timedelta(hours=hours)
        d = {"id": f"made{i:04d}", "at": iso(at), "session": name, "agent": "claude", "model": "claude-opus-5-5",
             "cwd": cwd_of(C.LIVE[name][0]) if name in C.LIVE else cwd_of("web"), **({"session_id": ids[name]} if name in ids else {}), **d}
        months.setdefault(at.strftime("%Y-%m"), []).append(d)
    for m, ds in months.items():
        write(os.path.join(CFG, "decisions", m + ".json"), json.dumps({"decisions": ds}), 0o600)


def mouse(a):
    """Mouse reports straight to ccs's pane: click X Y, wheel-up/wheel-down X Y [N], drag X1 Y1 X2 Y2 (cells from 1)."""
    n = [int(x) for x in a.at]
    seq = {"click": lambda: [(0, n[0], n[1], "M"), (0, n[0], n[1], "m")],
           "right": lambda: [(2, n[0], n[1], "M"), (2, n[0], n[1], "m")],
           "wheel-up": lambda: [(64, n[0], n[1], "M")] * (n[2] if len(n) > 2 else 1),
           "wheel-down": lambda: [(65, n[0], n[1], "M")] * (n[2] if len(n) > 2 else 1),
           "drag": lambda: [(0, n[0], n[1], "M")] + [(32, n[0] + (n[2] - n[0]) * i // 8, n[1] + (n[3] - n[1]) * i // 8, "M") for i in range(1, 9)] + ([] if a.hold else [(0, n[2], n[3], "m")])}[a.what]()
    for b, x, y, end in seq:
        tmux(INNER, "send-keys", "-t", "work:ccs", "-H", *[f"{c:02x}" for c in f"\x1b[<{b};{x};{y}{end}".encode()])
        time.sleep(0.03)
    time.sleep(0.5)
    if not a.quiet:
        look(a)


def fixtures(empty=False, heavy=False):
    for d in (BIN, LOGS, CFG, os.path.join(HOME, "t"), os.path.join(HOME, "tmp"), os.path.join(HOME, "inbox"), os.path.join(HOME, ".claude", "sessions")):
        os.makedirs(d, exist_ok=True)
    os.chmod(os.path.join(HOME, "t"), 0o700)
    if empty:
        write(os.path.join(HOME, "empty"), "1")
        write(os.path.join(HOME, "prs.json"), "{}")
        return {}, {}
    for p in (".claude.json", ".claude/.claude.json"):
        write(os.path.join(HOME, p), json.dumps({"oauthAccount": {"emailAddress": "you@example.com", "organizationName": "Example Org"}}))
    write(os.path.join(CFG, "settings.json"), json.dumps({"auto_update": False, "key_layout": 4}))
    prs = {}
    for repo, num, title, owner, kind in C.PRS:
        merge, review, rollup, failed, draft = C.KINDS[kind]
        body, comments, reviews, threads, files = C.pr_page(repo, title, kind)
        prs[f"example/{repo}#{num}"] = {
            "repo": "example/" + repo, "number": num, "title": title, "url": f"{C.GH}{repo}/pull/{num}", "owner": owner, "draft": draft, "auto": kind == "auto",
            "state": "MERGED" if kind == "merged" else "OPEN", "merge": merge, "review": review, "rollup": rollup, "failed": failed,
            "merge_fails": "Head branch was modified. Review and try the merge again." if kind == "ready_fails" else "",
            "head": uuid.uuid4().hex + "00000000", "branch": re.sub(r"[^a-z0-9]+", "-", title.lower()),
            "created": iso(now() - timedelta(hours=rnd.uniform(1, 90))), "updated": iso(now() - timedelta(minutes=rnd.uniform(5, 300))),
            "body": body, "files": files,
            # said at a fixed time, as on GitHub: a read never moves it
            "comments": [dated(c) for c in comments], "reviews": [dated(r) for r in reviews],
            "threads": [[f, l, r, [dated(c) for c in cs], *more] for f, l, r, cs, *more in threads]}
    write(os.path.join(HOME, "prs.json"), json.dumps(prs, indent=1))
    closed = history(heavy)
    live = {}
    for name, (repo, parent, kind, ask, reply) in C.LIVE.items():
        cwd = cwd_of(repo)
        os.makedirs(cwd, exist_ok=True)
        if kind == "new":
            live[name] = {"cwd": cwd, "parent": parent, "kind": kind, "sid": str(uuid.uuid4())}
            continue
        turns = [("user", ask)]
        for i in range(rnd.randint(2, 7)):
            turns += [("tool", rnd.choice([("Read", {"file_path": "src/app.ts"}), ("Bash", {"command": "git status --short"}), ("Grep", {"pattern": "total", "path": "src"})]))]
        turns.append(("assistant", reply))
        if kind == "long":
            turns = C.long_turns(ask, reply)
        ago = {"idle3d": timedelta(days=3), "done": timedelta(minutes=rnd.randint(6, 50)), "stuck": timedelta(minutes=73)}.get(kind, timedelta(minutes=rnd.randint(1, 25)))
        links = [p["url"] for p in prs.values() if p["owner"] == name]
        live[name] = {"cwd": cwd, "parent": parent, "kind": kind, "sid": conv(repo, turns, name, ago, custom=True, prs=links)}
    ids = {n: s["sid"] for n, s in live.items()}
    parents = {n: (s["sid"], s["parent"]) for n, s in live.items() if s["parent"]} | closed
    write(os.path.join(CFG, "launch-parents.json"), json.dumps({"parents": {
        n: {"child": n, "child_id": sid, "parent": p, "parent_id": ids[p], "at": iso(now() - timedelta(hours=5))} for n, (sid, p) in parents.items()}}))
    write(os.path.join(CFG, "orchestrator.json"), json.dumps({"session_id": ids["orchestrator"], "offered": True}))
    write_decisions(ids)
    made = iso(now() - timedelta(hours=4))
    item = lambda i, text, **k: {"id": i, "text": text, "created": made, **k}
    write(os.path.join(CFG, "lists.json"), json.dumps({"sessions": {
        "orchestrator": {"owner_id": ids["orchestrator"], "lists": {
            "todos": {"next": 8, "items": [
                item(1, "Ship the settings page on mobile", assignee="web-orchestrator"), item(2, "Get refunds right to the penny", assignee="payments-orchestrator"),
                item(3, "Make CI finish in under ten minutes", assignee="ci-cache-misses", notes="The cache key has the date in it."),
                item(4, "Tell the team the set-up guide changed", link=C.GH + "docs/pull/33"), item(5, "Decide who looks after the mobile app"),
                item(6, "Retry webhooks with backoff", done=iso(now() - timedelta(hours=2))), item(7, "Renew the staging certificate", done=made)]},
            "ideas": {"next": 3, "items": [item(1, "Run the checkout tests twice before calling them flaky"), item(2, "Alert on staging deploys slower than ten minutes")]}}},
        "currency-table": {"owner_id": ids["currency-table"], "lists": {"todos": {"next": 13, "items": [
            item(i, f"Add {c} with its minor units", **({"done": made} if i < 6 else {})) for i, c in enumerate(
                ["the dinar", "the krone", "the peso", "the won", "the baht", "the rand", "the shekel", "the zloty", "the forint", "the lira", "the dirham", "the rupiah"], 1)]}}}}}))
    write(os.path.join(HOME, "live.json"), json.dumps(live, indent=1))
    for repo in ("web", "payments-api", "infra", "data", "mobile", "docs"):
        git = lambda *a: subprocess.check_call(["git", "-C", cwd_of(repo), "-c", "user.name=Demo Dev", "-c", "user.email=dev@example.com", *a],
                                               env={"PATH": os.environ["PATH"], "HOME": HOME, "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"}, stdout=subprocess.DEVNULL)
        os.makedirs(cwd_of(repo), exist_ok=True)
        write(os.path.join(cwd_of(repo), "README.md"), f"# {repo}\n")
        git("init", "-q", "-b", "main"), git("add", "."), git("commit", "-q", "-m", "feat: first version")
    return live, prs


def dated(said):
    """said with its last field, minutes ago, as a time."""
    return said[:-1] + [iso(now() - timedelta(minutes=said[-1]))]


def pr_watch():
    """ccs watch's state, kept in step with prs.json, so ccs sees a watcher that has just looked."""
    with open(os.path.join(HOME, "prs.json")) as f:
        prs = json.load(f)
    with open(os.path.join(HOME, "live.json")) as f:
        live = json.load(f)
    out, t = {}, iso(now())
    for p in prs.values():
        r = {"url": p["url"], "repo": p["repo"], "number": p["number"], "title": p["title"], "state": p["state"].lower(), "head": p["head"], "base": "main",
             "head_ref": p["branch"], "threads": sum(not th[2] for th in p["threads"]), "origin": "local", "created_at": p["created"], "updated_at": p["updated"],
             "full_at": t, "read_at": t, "checks": {"SUCCESS": "success", "FAILURE": "failing", "PENDING": "pending"}[p["rollup"]],
             "review": {"APPROVED": "approved", "CHANGES_REQUESTED": "changes_requested"}.get(p["review"], "required"),
             "review_by": [a for a, s, *_ in p["reviews"] if s == "APPROVED"]}
        if p["owner"]:
            r["opened_by"] = {"name": p["owner"], "session": live[p["owner"]]["sid"]}
        if p["failed"]:
            r["failing"] = p["failed"]
            r["job_urls"] = {name: "https://example.test/jobs/42" for name in p["failed"]}
        if p["draft"]:
            r["draft"] = True
        if p.get("auto"):
            r.update(auto_merge=True, auto_merge_method="merge")
        if p["merge"] == "DIRTY":
            r["conflicts"] = True
        if p["state"] == "MERGED":
            r["merged_at"] = p.get("merged", p["updated"])
        out[p["url"]] = r
    path = os.path.join(CFG, "pr-watch.json")
    write(path + ".tmp", json.dumps({"author": "demo-dev", "owner": "", "started": iso(now() - timedelta(days=1)), "updated": t, "finished": t, "prs": out, "version": 2}))
    os.replace(path + ".tmp", path)


def tell(sid, plan, **kw):
    p = os.path.join(HOME, "inbox", sid, f"{time.time_ns()}.json")
    write(p + "~", json.dumps({"plan": plan, **kw}))
    os.replace(p + "~", p[:-1] if False else p)


def world(calm):
    """Something arrives every minute or so, until the playground is stopped."""
    with open(os.path.join(HOME, "live.json")) as f:
        live = json.load(f)
    events = [
        ("search-relevance", [(2, "say", "Titles at 3 put the shoes first in 94 of 100 searches."), (3, "ask", C.ASK2)]),
        ("docs-refresh", [(3, "tool", "Bash", {"command": "make links"}), (5, "result", "ok"), (3, "say", "Checked the links too: two were dead, both fixed."), (0, "end")]),
        ("web-orchestrator", [(4, "say", "image-uploads is nearly there: 40 MB photos use 48 MB of memory now, down from 1.2 GB."), (0, "end")]),
        ("scratch", [(5, "say", "One more thought: `saveIfValid` reads oddly when it returns false. Do you want it to throw instead?"), (0, "end")]),
        ("dependency-bumps", [(4, "tool", "Bash", {"command": "git rebase origin/main"}), (20, "result", "CONFLICT in package-lock.json"), (4, "say", "Rebased; the lock file was the only conflict."), (0, "end")]),
        ("payments-orchestrator", [(3, "say", "webhook-signatures is waiting for its checks. Nothing needs you here but refund-rounding."), (0, "end")]),
    ]
    flips = [("example/web#214", {"rollup": "SUCCESS"}), ("example/infra#131", {"rollup": "SUCCESS", "review": "APPROVED", "merge": "CLEAN"}),
             ("example/payments-api#847", {"rollup": "FAILURE", "failed": ["test"]}), ("example/web#209", {"merge": "BLOCKED"})]
    n, nxt = 0, time.time() + 60
    while True:
        pr_watch()
        if not calm and time.time() > nxt:
            name, plan = events[n % len(events)]
            tell(live[name]["sid"], plan)
            if n % 2 and n // 2 < len(flips):
                k, kw = flips[n // 2]
                with open(os.path.join(HOME, "prs.json")) as f:
                    db = json.load(f)
                db[k].update(kw, updated=iso(now()))
                write(os.path.join(HOME, "prs.json"), json.dumps(db, indent=1))
            print(time.strftime("%H:%M:%S"), name, flush=True)
            n, nxt = n + 1, time.time() + rnd.randint(45, 80)
        time.sleep(4)


# --- the sandbox and what's on its PATH
def sandbox(web_port=None):
    web = ""
    if web_port:
        web = f'(allow network-bind network-inbound (local tcp "localhost:{web_port}"))'
        write(os.path.join(HOME, "web-port"), str(web_port))
    py = os.path.realpath(sys.executable)
    prefix = os.path.realpath(sys.base_prefix)
    # terminals open before the playground starts are someone else's: never read or written
    ttys = "".join(f'(deny file-read* file-write* (literal "/dev/{t}"))\n' for t in sorted(set(
        subprocess.run(["/bin/ps", "-axo", "tty="], capture_output=True, text=True).stdout.split())) if t.startswith("ttys"))
    p = f"""(version 1)
(allow default)
(deny file-read* file-write* (subpath "{REAL}"))
(allow file-read* (subpath "{prefix}") (literal "{py}"))
(allow file-read-metadata (literal "{REAL}"))
(deny file-write*)
(allow file-write* (subpath "{HOME}") (literal "/dev/null") (literal "/dev/tty") (literal "/dev/ptmx") (literal "/dev/dtracehelper") (regex #"^/dev/ttys[0-9]+$") (regex #"^/dev/fd/"))
(deny network*)
{web}
(allow network* (local unix-socket (subpath "{HOME}")) (remote unix-socket (subpath "{HOME}")))
(deny process-exec (literal "/usr/bin/osascript") (literal "/usr/bin/open") (literal "/bin/launchctl") (literal "/usr/bin/pbcopy") (literal "/usr/bin/pbpaste") (literal "/usr/bin/security"))
(deny signal)
(allow signal (target same-sandbox))
(deny appleevent-send)
(deny sysctl-read (sysctl-name "kern.proc.all") (sysctl-name-prefix "kern.proc.uid") (sysctl-name-prefix "kern.proc.ruid") (sysctl-name-prefix "kern.proc.tty"))
{ttys}(allow process-exec* (literal "/bin/ps") (with no-sandbox))
"""
    write(os.path.join(HOME, "play.sb"), p)


PS = """#!/bin/sh
# only the playground's processes, however ps is asked: -ax lists them, and -p drops any other pid
mine=$(/bin/ps -axo pid=,ppid= | awk -v r="$(cat "$HOME/server.pid")" '{p[$1]=$2} END {for (i in p) {j=i; while (j>1 && j!=r) j=p[j]; if (j==r) printf "%s ", i}}')
want=; all=; n=$#
while [ $n -gt 0 ]; do
  a=$1; shift; n=$((n-1))
  case "$a" in
    -p) want="$want,$1"; shift; n=$((n-1));;
    -p*) want="$want,${a#-p}";;
    -o) set -- "$@" -o "$1"; shift; n=$((n-1));;
    -*o) f=$(printf %s "${a%o}" | tr -d axAe); [ "$f" = - ] || set -- "$@" "$f"; set -- "$@" -o "$1"; shift; n=$((n-1)); all=1;;
    -*) f=$(printf %s "$a" | tr -d axAe); [ "$f" = - ] || set -- "$@" "$f"; [ "$f" = "$a" ] || all=1;;
    ax*|aux*) all=1; f=$(printf %s "$a" | tr -d ax); [ -z "$f" ] || set -- "$@" "-$f";;
    *) set -- "$@" "$a";;
  esac
done
pids=$(for p in $(printf %s "${want:-$mine}" | tr , ' '); do case " $mine" in (*" $p "*) printf ',%s' "$p";; esac; done)
[ -n "$pids" ] || exit 1
# inside, a stand-in is claude; outside its command line must not look like one (see binaries)
out=$(/bin/ps "$@" -p "${pids#,}") || exit 1
printf '%s\n' "$out" | sed -E "s#[^ ]+ -I $HOME/bin/practice-agent atlas #$HOME/bin/codex #;s#[^ ]+ -I $HOME/bin/practice-agent orbit #$HOME/bin/agy #;s#$HOME/bin/stand-in#$HOME/bin/claude#g"
"""
STUB = """#!/bin/sh
# stands in for the real {0}: nothing outside the playground hears of it
in=; [ -t 0 ] || case {0} in pbcopy) in=$(cat); printf %s "$in" > "$HOME/clipboard";; esac
printf '%s %s %s\\n' "$(date +%T)" {0} "$*" >> "$HOME/logs/stubs.log"
{1}
"""


def binaries(ccs):
    shutil.copy(os.path.realpath(ccs), os.path.join(BIN, "ccs"))
    py = os.path.realpath(sys.executable)
    for src, dst in (("fake_claude.py", "stand-in"), ("fake_gh.py", "gh"), ("fake_agent.py", "practice-agent")):
        with open(os.path.join(HERE, src)) as f:
            write(os.path.join(BIN, dst), f"#!{py} -I\n" + f.read().split("\n", 1)[1], 0o755)
    for agent, alias in (("codex", "atlas"), ("agy", "orbit")):
        write(os.path.join(BIN, agent), f'#!/bin/sh\nexec {BIN}/practice-agent launch {alias} "$@"\n', 0o755)
    # The process table is everyone's: a process named claude with --resume and
    # no session file is, to the user's real ccs, a session stuck starting. So
    # the stand-in runs under another name, which only the playground's ps
    # turns back into claude.
    write(os.path.join(BIN, "claude"), f'#!/bin/sh\nexec {BIN}/stand-in "$@"\n', 0o755)
    write(os.path.join(BIN, "ps"), PS, 0o755)
    # Without a boot ID ccs cannot record sessions for same-boot recovery.
    write(os.path.join(BIN, "sysctl"), '#!/bin/sh\n[ "$*" = "-n kern.boottime" ] || exit 1\necho practice-boot\n', 0o755)
    for name, tail in (("osascript", "exit 0"), ("open", "exit 0"), ("launchctl", "exit 1"), ("pbcopy", "exit 0"), ("pbpaste", 'cat "$HOME/clipboard" 2>/dev/null'),
                       ("security", "exit 44"), ("terminal-notifier", "exit 0"), ("curl", "exit 7"), ("brew", "exit 1")):
        write(os.path.join(BIN, name), STUB.format(name, tail), 0o755)
    os.symlink(os.path.realpath(tool("tmux")), os.path.join(BIN, "tmux"))


def env(**kw):
    return {"HOME": HOME, "CCSPLAY": os.environ.get("CCSPLAY", ""), "CLAUDE_CONFIG_DIR": os.path.join(HOME, ".claude"), "TERM": "tmux-256color", "COLORTERM": "truecolor", "SHELL": "/bin/sh", "USER": "demo",
            "LOGNAME": "demo", "PATH": f"{BIN}:/usr/bin:/bin", "LANG": "en_GB.UTF-8", "TMPDIR": os.path.join(HOME, "tmp"), "TMUX_TMPDIR": os.path.join(HOME, "t"),
            "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "ENV": os.path.join(HOME, ".profile"), **kw}


def boxed(*cmd, **kw):
    return subprocess.run(["sandbox-exec", "-f", os.path.join(HOME, "play.sb"), *cmd], env=env(), cwd=HOME, **kw)


def start_server(*args):
    library = os.path.join(HOME, "tty.dylib")
    if not os.path.exists(library):
        subprocess.run(["cc", "-dynamiclib", os.path.join(HERE, "tty.c"), "-o", library], check=True)
    boxed("/usr/bin/env", "DYLD_INSERT_LIBRARIES=" + library, os.path.join(BIN, "tmux"), *args, check=True)


def tmux(sock, *a, **kw):
    return subprocess.run([tool("tmux"), "-S", sock, *a], env=env(), check=kw.pop("check", True), text=True, capture_output=True, **kw).stdout


def been_awake():
    """Tell ccs the machine has been awake for a day: it judges a turn stuck
    only by time it knows was awake, and this HOME's record starts now."""
    path = os.path.join(CFG, "sleep.json")
    for _ in range(40):
        if os.path.exists(path):
            first = json.load(open(path))[0]
            at = datetime.fromisoformat(first["at"]) - timedelta(days=1)
            boot = min(datetime.fromisoformat(first["boot"]), at - timedelta(hours=1))
            write(path, json.dumps([{**first, "at": at.isoformat(), "boot": first["boot"] if boot.isoformat() == first["boot"] else boot.isoformat()}, first]))
            return
        time.sleep(0.25)


def accounts():
    base = os.path.join(HOME, ".claude-swap-backup")
    slots = {}
    for n in ("1", "2"):
        email = f"demo{n}@example.com"
        uid, org = str(uuid.uuid4()), str(uuid.uuid4())
        slots[n] = dict(email=email, uuid=uid, organizationUuid=org, organizationName="Team " + n)
        profile = os.path.join(base, "sessions", n + "-" + email)
        write(os.path.join(profile, ".claude.json"), json.dumps(dict(oauthAccount=dict(
            emailAddress=email, accountUuid=uid, organizationUuid=org, organizationName="Team " + n))))
        os.makedirs(os.path.join(profile, "sessions"))
        os.symlink(os.path.join(HOME, ".claude", "projects"), os.path.join(profile, "projects"))
    write(os.path.join(base, "sequence.json"), json.dumps(dict(activeAccountNumber=1, accounts=slots)))
    write(os.path.join(BIN, "cswap"), """#!/bin/sh
[ "$1" = run ] && [ "$3" = -- ] || exit 2
case "$2" in 1|2) slot=$2;; *) exit 2;; esac
export CLAUDE_CONFIG_DIR="$HOME/.claude-swap-backup/sessions/$slot-demo$slot@example.com"
shift 3
exec "$@"
""", 0o755)


def up(a):
    if a.empty and (a.agents or a.heavy or a.away or a.accounts):
        sys.exit("Use --empty without the populated fixtures")
    if os.path.exists(HOME):
        sys.exit(f"{HOME} is there already: play.py down first")
    os.makedirs(HOME, 0o700)
    sandbox(a.web_port)
    live, _ = fixtures(a.empty, a.heavy)
    binaries(a.ccs or tool("ccs"))
    if a.offline or a.refuse:
        write(os.path.join(HOME, "outage"), "offline" if a.offline else str(time.time() + a.refuse))
    if a.away:
        write(os.path.join(CFG, "away.json"), json.dumps({"used": iso(now() - timedelta(hours=12))}))
        events = []
        for i, name in enumerate(("nightly-export", "form-validation")):
            events.append(dict(event="session_done", at=iso(now() - timedelta(hours=3-i)),
                               session=name, session_id=live[name]["sid"], cwd=live[name]["cwd"],
                               reason="says it's finished: The example tests passed."))
        events.append(dict(event="merged", at=iso(now() - timedelta(minutes=40)),
                           pr=C.GH + "web/pull/199", title="Keep the export date in local time"))
        write(os.path.join(HOME, "Library", "Logs", "ccs", "pr-events.jsonl"),
              "".join(json.dumps(event, separators=(",", ":")) + "\n" for event in events))
    if a.accounts:
        accounts()
    write(os.path.join(HOME, ".profile"), f"PATH={BIN}:/usr/bin:/bin; export PATH; PS1='$ '\n")
    write(os.path.join(HOME, "in.conf"), "set -g prefix None\nset -g default-terminal tmux-256color\nset -ga terminal-overrides ',*:Tc'\nset -g focus-events on\nset -g allow-passthrough on\n"
          "set -g default-command '/bin/sh'\nset -g status-right ''\nset -g status-style 'bg=colour236,fg=colour250'\nset -g escape-time 10\nset -g history-limit 5000\nset -g renumber-windows off\nset -g allow-rename off\nset -g set-clipboard on\n")
    write(os.path.join(HOME, "out.conf"), "set -g prefix None\nset -g status off\nset -g default-terminal tmux-256color\nset -ga terminal-overrides ',*:Tc'\nset -g escape-time 10\nset -g set-clipboard on\nset -g focus-events on\n"
          + ("set -g window-style 'bg=#ffffff,fg=#1f2328'\n" if a.light else ""))
    write(os.path.join(HOME, "startup.json"), json.dumps(vars(a)))
    start(a, live)


def start(a, live):
    size = ("-x", str(a.cols), "-y", str(a.rows))
    start_server("-S", INNER, "-f", os.path.join(HOME, "in.conf"), "new-session", "-d", "-s", "work", "-n", "ccs", *size)
    write(os.path.join(HOME, "server.pid"), tmux(INNER, "display-message", "-p", "#{pid}").strip())
    if not a.empty:
        boxed(os.path.join(BIN, "ccs"), "hook", "install", capture_output=True)
    extra = "NO_COLOR=1 " if a.no_color else ""
    if a.web_port:
        extra += f"CCS_PLAYGROUND_WEB_PORT={a.web_port} "
    extra += "COLORFGBG='0;15' " if a.light else ""
    later = []  # asked once ccs runs, so it holds them; terraform-drift asks before, so it doesn't
    for name, s in live.items():
        d = os.path.join(HOME, "inbox", s["sid"])
        os.makedirs(d, exist_ok=True)
        k = s["kind"]
        if k == "busy":
            tell(s["sid"], C.busy_plan(40))
        elif k == "stuck":
            tell(s["sid"], [(0, "tool", "Bash", {"command": "make rebuild-cache | tee build.log", "description": "Rebuild the cache once with the fixed key"}), (999999, "result", "ok")], since=72 * 60)
        elif k == "ask":
            later.append((s["sid"], [(1, "ask", C.ASK)]))
        elif k == "perm":
            later.append((s["sid"], [(1, "perm", "psql payments_test -f recalculate.sql", "Recalculate every refund in the test database")]))
        elif k == "perm2":
            tell(s["sid"], [(1, "perm", "terraform apply -auto-approve staging.plan", "Put the two firewall rules and the label back")])
        elif k == "error":
            tell(s["sid"], [(1, "error", "API Error: 529 Overloaded. The service is busy; try again in a moment.")])
        flag = "--session-id" if k == "new" else "--resume"
        tmux(INNER, "new-window", "-d", "-t", "work:", "-n", name, "-c", s["cwd"], f"exec {BIN}/stand-in {flag} {s['sid']} --name {name}")
    if live and a.agents:
        for agent, alias, flag in (("codex", "atlas", "resume"), ("agy", "orbit", "--conversation")):
            for kind in ("idle", "busy", "long", "question", "finished"):
                name = f"{agent}-{kind}"
                tmux(INNER, "new-window", "-d", "-t", "work:", "-n", name, "-c", cwd_of("web"),
                     f"exec {BIN}/practice-agent {alias} {flag} {uuid.uuid4()} {kind}")
    py = os.path.realpath(sys.executable)
    os.makedirs(os.path.join(HOME, "world"), exist_ok=True)
    for f in ("play.py", "content.py"):
        shutil.copy(os.path.join(HERE, f), os.path.join(HOME, "world", f))
    if live:
        pr_watch()
        tmux(INNER, "new-session", "-d", "-s", "world", "-c", HOME, f"exec {py} {HOME}/world/play.py world{' --calm' if a.calm else ''} > {LOGS}/world.log 2>&1")
    start_server("-S", OUTER, "-f", os.path.join(HOME, "out.conf"), "new-session", "-d", "-s", "eyes", *size, f"exec tmux -S {INNER} attach -t work")
    time.sleep(0.5)
    tmux(INNER, "send-keys", "-t", "work:ccs", f"{extra}ccs", "Enter")
    end = time.time() + 15
    while time.time() < end and ("? help" if not live else "message ") not in tmux(OUTER, "capture-pane", "-p", "-t", "eyes"):
        time.sleep(0.2)
    for sid, plan in later:
        tell(sid, plan)
    print(f"up: {HOME}, inner server {INNER}, outer {OUTER}")
    been_awake()


def recorded(pid):
    path = os.path.join(HOME, "Library", "Caches", "ccs", "open-sessions.json")
    try:
        with open(path) as f:
            records = json.load(f).get("procs", {})
    except FileNotFoundError:
        return False
    return any((row.get("host") or {}).get("pid") == pid for row in records.values())


def crash(_):
    """Lose the practice host, then start ccs alone against the same record."""
    with open(os.path.join(HOME, "startup.json")) as f:
        a = argparse.Namespace(**json.load(f))
    if a.web_port is not None:
        a.web_port = web_port(a.web_port)
    with open(os.path.join(HOME, "server.pid")) as f:
        pid = int(f.read())
    for _ in range(60):
        if recorded(pid):
            break
        time.sleep(0.25)
    else:
        sys.exit("No practice sessions recorded yet. Start a populated copy first.")
    if int(tmux(INNER, "display-message", "-p", "#{pid}")) != pid:
        sys.exit("Practice server changed")
    tmux(INNER, "kill-server")
    time.sleep(1)
    sandbox(a.web_port)
    write(os.path.join(HOME, "restarted"), "1")
    start(a, {})


def prove(_):
    bad = 0

    def check(what, ok, detail=""):
        nonlocal bad
        bad += not ok
        print(("ok    " if ok else "FAIL  ") + what + (f"  ({detail})" if detail else ""))

    sh = lambda c: boxed("/bin/sh", "-c", c, capture_output=True, text=True)
    for f in (".claude/settings.json", ".claude/projects", "Library/Application Support/ccs/settings.json", ".config/gh/hosts.yml"):
        if os.path.exists(os.path.join(REAL, f)):
            check(f"can't read the real ~/{f}", sh(f"ls '{REAL}/{f}'; cat '{REAL}/{f}'").returncode != 0)
    probe = os.path.join(REAL, ".ccsplay-probe")
    check("can't write in the real home", sh(f"touch '{probe}'").returncode != 0 and not os.path.exists(probe))
    r = sh("command -v gh; command -v claude; command -v osascript; command -v ccs; command -v tmux; command -v ps").stdout.split()
    check("gh, claude, osascript, ccs, tmux and ps are the playground's", len(r) == 6 and all(p.startswith(BIN) for p in r))
    for b in ("osascript", "open", "pbcopy", "security"):
        check(f"/usr/bin/{b} won't run", sh(f"/usr/bin/{b} </dev/null").returncode == 126)
    check("no network", boxed(os.path.realpath(sys.executable), "-I", "-c", "import socket; socket.create_connection(('1.1.1.1', 443), 3)", capture_output=True).returncode != 0)
    p = subprocess.Popen(["sleep", "60"])
    check("can't signal a process outside", sh(f"kill {p.pid}").returncode != 0 and p.poll() is None)
    p.kill()
    socks = subprocess.run(["sh", "-c", "ls /private/tmp/tmux-$(id -u)/* 2>/dev/null"], capture_output=True, text=True).stdout.split()
    for s in socks[:3]:
        check(f"can't reach the tmux server {os.path.basename(s)}", sh(f"tmux -S {s} list-sessions").returncode != 0)
    seen = sh("ps -axo pid=,command=").stdout
    out = subprocess.run(["/bin/ps", "-axo", "pid="], capture_output=True, text=True).stdout.split()
    table = subprocess.run(["/bin/ps", "-axo", "command="], capture_output=True, text=True).stdout.splitlines()
    shown = [l for l in table if HOME in l and not l.startswith("/bin/zsh -c source") and any(os.path.basename(w) in ("claude", "codex", "agy") for w in l.split()[:4])]
    check("from outside, no stand-in looks like a real agent", not shown, shown[0][:150] if shown else "")
    check("ps lists only the playground's processes", "ccsplay" in seen and len(seen.splitlines()) < 90, f"{len(seen.splitlines())} of {len(out)}")
    own = {json.load(open(f))["name"] for f in (os.path.join(HOME, ".claude", "sessions", n) for n in os.listdir(os.path.join(HOME, ".claude", "sessions"))) if f.endswith(".json")}
    from pathlib import Path
    for path in Path(HOME).glob(".claude-swap-backup/sessions/*/sessions/*.json"):
        own.add(json.loads(path.read_text())["name"])
    if os.path.isdir(os.path.join(HOME, ".codex")):
        own.update(f"{agent}-{kind}" for agent in ("codex", "agy") for kind in ("idle", "busy", "long", "question", "finished"))
    from pathlib import Path
    launch = Path(HOME, "Library/Caches/ccs/launch")
    if launch.is_dir():
        own.update(folder.name for folder in launch.iterdir() if folder.is_dir())
    got = {l.split(" · ")[0] for l in sh("ccs sessions").stdout.splitlines() if " · " in l and not l.startswith(" ")}
    check("ccs itself lists only the playground's sessions", (not got and not own) if os.path.exists(os.path.join(HOME, "empty")) else (got or os.path.exists(os.path.join(HOME, "restarted"))) and got <= own, f"{len(got)} rows, {len(got - own)} not ours")
    other = subprocess.Popen(["sleep", "60"])
    check("ps -E -p of a process outside says nothing", not sh(f"ps -E -ww -o command= -p {other.pid}").stdout.strip())
    other.kill()
    tty = next((t for t in subprocess.run(["/bin/ps", "-axo", "tty="], capture_output=True, text=True).stdout.split() if t.startswith("ttys") and f'"/dev/{t}"' in open(os.path.join(HOME, "play.sb")).read()), None)
    if tty:
        check("can't open a terminal that was here before", sh(f": < /dev/{tty}").returncode != 0)
    pids = sh("ps -axo pid=").stdout.split()
    fds = subprocess.run(["lsof", "-nP", "-a", "-p", ",".join(pids)], capture_output=True, text=True).stdout.splitlines()[1:]
    leaks = [l for l in fds if REAL in l and os.path.realpath(sys.base_prefix) not in l]
    net = [l for l in fds if " IPv4 " in l or " IPv6 " in l]
    port_file = os.path.join(HOME, "web-port")
    if os.path.exists(port_file):
        port = web_port(open(port_file).read())
        for host, number in (("127.0.0.1", 0), ("192.0.2.1", port)):
            code = f"import socket; s = socket.socket(); s.bind(('{host}', {number})); s.listen()"
            probe = boxed(os.path.realpath(sys.executable), "-I", "-c", code, capture_output=True)
            check(f"can't listen on {host}:{number}", b"PermissionError" in probe.stderr)
        allowed = re.compile(rf"^ccs\s+.* IPv4 .* TCP 127\.0\.0\.1:{port}(?: \(LISTEN\)|->127\.0\.0\.1:\d+ \(ESTABLISHED\))$")
        net = [line for line in net if not allowed.fullmatch(line)]
    check("no open file in the real home, no unexpected network socket", not leaks and not net, "; ".join((leaks + net)[:2]))
    sys.exit(bool(bad))


def keys(a):
    for k in a.keys:
        tmux(OUTER, "send-keys", "-t", "eyes", *(["-l"] if a.literal else []), "--", k)
        with open(os.path.join(LOGS, "keys.log"), "a") as f:
            f.write(f"{time.strftime('%T')} {k}\n")
        time.sleep(a.gap)
    time.sleep(a.wait)
    if not a.quiet:
        look(a)


def inside(a):
    """Like run, through the playground's own tmux server, which is boxed: works
    from a caller that is in a sandbox of its own, where sandbox-exec can't."""
    r = subprocess.run([tool("tmux"), "-S", INNER, "run-shell", " ".join(a.rest[1:] if a.rest[:1] == ["--"] else a.rest) + " 2>&1"], capture_output=True, text=True)
    print((r.stdout + r.stderr).rstrip("\n"))
    sys.exit(r.returncode)


def look(a):
    time.sleep(0)
    print(tmux(OUTER, "capture-pane", "-p", "-t", "eyes").rstrip("\n"))
    if getattr(a, "png", None):
        cols, rows = map(int, tmux(OUTER, "display-message", "-p", "-t", "eyes", "#{pane_width} #{pane_height}").split())
        ansi = tmux(OUTER, "capture-pane", "-e", "-p", "-t", "eyes").rstrip("\n").replace("\n", "\x1b[0m\r\n")
        cast = a.png + ".cast"
        write(cast, json.dumps({"version": 2, "width": cols, "height": rows}) + "\n" + json.dumps([0.0, "o", ansi]) + "\n" + json.dumps([1.0, "o", ""]) + "\n")
        theme = ["--theme", "github-light"] if a.light else ["--theme", "monokai"]
        subprocess.check_call([tool("agg"), "-q", *theme, "--font-size", str(a.font), cast, a.png + ".gif"])
        subprocess.check_call(["sips", "-s", "format", "png", a.png + ".gif", "--out", a.png], stdout=subprocess.DEVNULL)
        os.remove(cast), os.remove(a.png + ".gif")


def down(_):
    for s in (OUTER, INNER):
        tmux(s, "kill-server", check=False)
    time.sleep(0.3)
    if os.path.isdir(HOME) and os.path.exists(os.path.join(HOME, "play.sb")):
        shutil.rmtree(HOME, ignore_errors=True)
    print("down:", "gone" if not os.path.exists(HOME) else f"{HOME} is still there")


p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
s = p.add_subparsers(dest="cmd", required=True)
s.add_parser("crash")
s.add_parser("merged").add_argument("pr")
u = s.add_parser("up")
def web_port(value):
    port = int(value)
    if not 1024 <= port <= 65535:
        raise argparse.ArgumentTypeError("expected a port between 1024 and 65535")
    return port

u.add_argument("--web-port", type=web_port, help="allow the practice ccs to listen on this loopback TCP port only")
u.add_argument("--ccs"), u.add_argument("--cols", type=int, default=150), u.add_argument("--rows", type=int, default=45)
for opt in ("heavy", "offline", "accounts", "away"):
    u.add_argument("--" + opt, action="store_true")
u.add_argument("--refuse", type=int, metavar="SECONDS")
u.add_argument("--agents", action="store_true")
u.add_argument("--empty", action="store_true", help="start without sample sessions, settings, hooks or PRs")
for f in ("--no-color", "--light", "--calm"):
    u.add_argument(f, action="store_true")
s.add_parser("prove"), s.add_parser("down")
w = s.add_parser("world")
w.add_argument("--calm", action="store_true")
k = s.add_parser("keys")
k.add_argument("-l", dest="literal", action="store_true"), k.add_argument("-q", dest="quiet", action="store_true")
k.add_argument("--gap", type=float, default=0.15), k.add_argument("--wait", type=float, default=0.6), k.add_argument("keys", nargs="+")
mo = s.add_parser("mouse")
mo.add_argument("--hold", action="store_true"), mo.add_argument("-q", dest="quiet", action="store_true")
mo.add_argument("what", choices=["click", "right", "wheel-up", "wheel-down", "drag"]), mo.add_argument("at", nargs="+")
l = s.add_parser("look")
l.add_argument("png", nargs="?"), l.add_argument("--font", default=os.environ.get("CCSPLAY_FONT", "13")), l.add_argument("--light", action="store_true")
i = s.add_parser("inside")
i.add_argument("rest", nargs=argparse.REMAINDER)
r = s.add_parser("run")
r.add_argument("rest", nargs=argparse.REMAINDER)
if __name__ == "__main__":
    a = p.parse_args()
    if a.cmd == "merged":
        if not re.fullmatch(r"example/[a-z0-9-]+#[0-9]+", a.pr):
            sys.exit("Use a practice PR such as example/web#214")
        sys.exit(boxed(os.path.join(BIN, "gh"), "practice-merge", a.pr).returncode)
    if a.cmd == "run":
        sys.exit(boxed("/bin/sh", "-c", " ".join(a.rest[1:] if a.rest[:1] == ["--"] else a.rest)).returncode)
    {"crash": crash, "up": up, "prove": prove, "down": down, "keys": keys, "look": look, "mouse": mouse, "inside": inside, "world": lambda a: world(a.calm)}[a.cmd](a)
