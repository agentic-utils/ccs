#!/usr/bin/env python3
"""A stand-in `gh` for the ccs playground, over $HOME/prs.json: it answers
ccs's PR queries and carries out merge, draft, close, review and comment on the
made-up PRs, so what you do shows. Every call is logged in $HOME/logs/gh.log,
and one it doesn't know fails loudly there."""
import fcntl, json, os, re, sys
from datetime import datetime, timezone

HOME = os.environ["HOME"]
DB = os.path.join(HOME, "prs.json")
args = sys.argv[1:]
stdin = ""
if "--input" in args or any(a.endswith("=@-") for a in args) or ("--body-file" in args and "-" in args):
    stdin = sys.stdin.read()


def log(kind, text):
    with open(os.path.join(HOME, "logs", "gh.log"), "a") as f:
        f.write(json.dumps({"at": datetime.now().isoformat(timespec="seconds"), "kind": kind, "args": args, "stdin": stdin[:2000], "note": text}) + "\n")


def load():
    with open(DB) as f:
        return json.load(f)


def change(key, **kw):
    with open(DB + ".lock", "w") as lk:
        fcntl.flock(lk, fcntl.LOCK_EX)
        db = load()
        db[key].update(kw, updated=datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))
        with open(DB + ".tmp", "w") as f:
            json.dump(db, f, indent=1)
        os.replace(DB + ".tmp", DB)


def die(msg, code=1):
    log("fail", msg)
    print(msg, file=sys.stderr)
    sys.exit(code)


def now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


db = load()
if args[:1] == ["practice-merge"]:
    if args[1] not in db:
        die("Unknown practice PR")
    change(args[1], state="MERGED", merged=now(), merged_by="demo-reviewer")
    sys.exit(0)
outage = os.path.join(HOME, "outage")
if os.path.exists(outage) and args[:1] != ["auth"]:
    with open(outage) as f:
        until = f.read()
    if until == "offline":
        die("error connecting to api.github.com")
    if datetime.now(timezone.utc).timestamp() < float(until):
        die("HTTP 403: secondary rate limit exceeded")


def reviews(p):
    return {"totalCount": len(p["reviews"]), "nodes": [
        {"author": {"login": a}, "state": s, "commit": {"oid": p["head"]}} for a, s, _, _ in p["reviews"]]}


def thread_more(t):
    """What a thread's fifth part changes: outdated, side, start (a range), whole_file, hunk."""
    return t[4] if len(t) > 4 else {}


def thread_node(key, i, t, comment):
    f, line, resolved, cs = t[:4]
    x = thread_more(t)
    gone = x.get("outdated") or x.get("whole_file")
    return {"id": f"{key}:{i}", "viewerCanReply": True, "viewerCanResolve": not resolved, "viewerCanUnresolve": resolved, "isResolved": resolved, "isOutdated": x.get("outdated", False), "path": f, "line": None if gone else line, "originalLine": line,
            "startLine": None if gone else x.get("start"), "originalStartLine": x.get("start"), "diffSide": x.get("side", "RIGHT"),
            "subjectType": "FILE" if x.get("whole_file") else "LINE", "first": {"nodes": [{"diffHunk": x.get("hunk", "")}]},
            "comments": {"totalCount": len(cs), "nodes": [comment(*c) for c in cs]}}


def node(key):
    p = db.get(key)
    if not p:
        return None
    checks = [{"name": "test", "conclusion": "SUCCESS" if p["rollup"] != "PENDING" else ""}]
    checks += [{"name": f, "conclusion": "FAILURE", "detailsUrl": "https://example.test/jobs/42"} for f in p["failed"]]
    return {
        "mergedBy": {"login": p["merged_by"]} if p.get("merged_by") else None,
        "mergedAt": p.get("merged"), "number": p["number"], "title": p["title"], "state": p["state"], "isDraft": p["draft"], "url": p["url"],
        "mergeStateStatus": "DRAFT" if p["draft"] else p["merge"], "reviewDecision": p["review"],
        "mergeable": "CONFLICTING" if p["merge"] == "DIRTY" else "MERGEABLE",
        "headRefOid": p["head"], "headRefName": p["branch"], "baseRefName": "main", "createdAt": p["created"], "updatedAt": p["updated"],
        "autoMergeRequest": {"mergeMethod": "MERGE"} if p.get("auto") else None,
        "latestOpinionatedReviews": reviews(p), "reviewThreads": {"totalCount": len(p["threads"]), "nodes": [{"isResolved": t[2], "isOutdated": thread_more(t).get("outdated", False), "comments": {"totalCount": len(t[3]), "nodes": []}} for t in p["threads"]]},
        "commits": {"nodes": [{"commit": {"statusCheckRollup": {"state": p["rollup"], "contexts": {"nodes": checks}}}}]}}


def page(key):
    p = db.get(key)
    if not p:
        return {"data": {"repository": None}}
    c = lambda a, b, m: {"author": {"login": a}, "body": b, "createdAt": m}
    ts = [thread_node(key, i, t, c) for i, t in enumerate(p["threads"])]
    return {"data": {"repository": {"pullRequest": {
        "body": p["body"], "updatedAt": p["updated"], "headRefOid": p["head"], "author": {"login": "demo-dev", "name": "Demo Dev"},
        "latestOpinionatedReviews": reviews(p), "commits": {"nodes": [{"commit": {"oid": p["head"], "parents": {"totalCount": 0, "nodes": []}}}]},
        "comments": {"totalCount": len(p["comments"]), "nodes": [c(*x) for x in p["comments"]]},
        "reviews": {"totalCount": len(p["reviews"]), "nodes": [
            {"author": {"login": a}, "state": s, "body": b, "submittedAt": m} for a, s, b, m in p["reviews"]]},
        "reviewThreads": {"totalCount": len(ts), "nodes": ts}}}}}


def target():
    for a in args:
        if m := re.match(r"https://github.com/([^/]+/[^/]+)/pull/(\d+)", a):
            return f"{m[1]}#{m[2]}"
    repo = next((args[i + 1] for i, a in enumerate(args) if a in ("-R", "--repo")), None)
    num = next((a for a in args[2:] if a.isdigit()), None)
    return f"{repo}#{num}" if repo and num else die(f"playground gh: no PR in {args}")


def merge(key, auto):
    p = db.get(key) or die("GraphQL: Could not resolve to a PullRequest")
    if p["state"] != "OPEN":
        die(f"Pull request {key} is already {p['state'].lower()}")
    if p.get("merge_fails"):
        die(f"X Pull request {key} is not mergeable: {p['merge_fails']}")
    if p["merge"] == "DIRTY":
        die(f"X Pull request {key} is not mergeable: the merge commit cannot be cleanly created.")
    if p["draft"]:
        die("GraphQL: Pull Request is still a draft (mergePullRequest)")
    if p["merge"] != "CLEAN" and "--admin" not in args:
        if auto:
            change(key, auto=True)
            return log("ok", "auto-merge on")
        die(f"X Pull request {key} is not mergeable: the base branch policy prohibits the merge.")
    change(key, state="MERGED", merged=now())
    log("ok", "merged")


if args[:1] == ["auth"]:
    print("gho_playground" if "token" in args else "Logged in to github.com account demo-dev")
elif args[:1] == ["pr"] and len(args) > 1:
    key, verb = target(), args[1]
    if verb == "merge":
        merge(key, "--auto" in args) if "--disable-auto" not in args else change(key, auto=False)
    elif verb == "ready":
        change(key, draft="--undo" in args)
    elif verb in ("close", "reopen"):
        change(key, state="CLOSED" if verb == "close" else "OPEN")
    elif verb == "review":
        body = next((args[i + 1] for i, a in enumerate(args) if a in ("-b", "--body")), stdin)
        st = "APPROVED" if "--approve" in args or "-a" in args else "CHANGES_REQUESTED" if "--request-changes" in args or "-r" in args else "COMMENTED"
        change(key, reviews=db[key]["reviews"] + [["demo-dev", st, body, now()]])
    elif verb == "comment":
        body = next((args[i + 1] for i, a in enumerate(args) if a in ("-b", "--body")), stdin)
        change(key, comments=db[key]["comments"] + [["demo-dev", body, now()]])
    elif verb == "view":
        n = node(key)
        print(json.dumps(n))
    else:
        die(f"playground gh doesn't know: gh {' '.join(args)}")
    log("ok", verb)
elif args[:1] == ["api"] and len(args) > 1 and "graphql" not in args:
    path = next((a for a in args[1:] if a.startswith(("repos/", "/repos/", "user", "/user", "search"))), "").lstrip("/")
    m = re.match(r"repos/([^/]+/[^/]+)/pulls/(\d+)(/\w+)?(\?.*)?$", path)
    if re.fullmatch(r"repos/[^/]+/[^/]+", path):
        if "-i" in args or "--include" in args:
            print("HTTP/2.0 200 OK\r\nContent-Type: application/json\r\nEtag: W/\"playground\"\r\n\r")
        print(json.dumps({"full_name": path[6:], "default_branch": "main", "allow_merge_commit": True, "allow_squash_merge": True,
                          "allow_rebase_merge": False, "allow_auto_merge": True, "permissions": {"admin": True, "push": True, "pull": True}}))
    elif path.startswith("user"):
        print("demo-dev" if "--jq" in args or "-q" in args else json.dumps({"login": "demo-dev"}))
    elif m and m[3] == "/files":
        p = db.get(f"{m[1]}#{m[2]}")
        first = not re.search(r"[?&]page=([2-9])", path)
        print(json.dumps([{"filename": f, "status": s, "patch": t, "previous_filename": (more or [None])[0], "additions": sum(l[:1] == "+" for l in t.split("\n")),
                           "deletions": sum(l[:1] == "-" for l in t.split("\n"))} for f, s, t, *more in p["files"]] if p and first else []))
    elif m and m[3] == "/comments" and "POST" in args:  # a review comment on a line
        d = dict(a.split("=", 1) for a in args if "=" in a)
        k = f"{m[1]}#{m[2]}"
        change(k, threads=db[k]["threads"] + [[d["path"], int(d["line"]), False, [["demo-dev", d["body"], now()]], {"side": d.get("side", "RIGHT")}]])
        log("ok", "line comment")
        print("{}")
    elif (c := re.match(r"repos/([^/]+/[^/]+)/issues/(\d+)/comments$", path)) and "POST" in args:
        d = dict(a.split("=", 1) for a in args if "=" in a)
        k = f"{c[1]}#{c[2]}"
        change(k, comments=db[k]["comments"] + [["demo-dev", d["body"], now()]])
        log("ok", "comment")
        print("{}")
    elif m and m[3] == "/merge":
        merge(f"{m[1]}#{m[2]}", False)
        print(json.dumps({"merged": True}))
    elif m and m[3] == "/reviews":
        d = json.loads(stdin or "{}")
        d.update(a.split("=", 1) for a in args if "=" in a)
        k = f"{m[1]}#{m[2]}"
        change(k, reviews=db[k]["reviews"] + [["demo-dev", {"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED"}.get(d.get("event"), "COMMENTED"), d.get("body", ""), now()]])
        log("ok", "review")
        print("{}")
    else:
        die(f"playground gh doesn't know: gh {' '.join(args)}")
elif args[:1] == ["api"]:
    q = next((a[6:] for a in args if a.startswith("query=")), stdin)
    fields = dict(a.split("=", 1) for a in args if "=" in a and not a.startswith("query="))
    if "mutation" in q and "id" in fields:
        key, index = fields["id"].rsplit(":", 1)
        threads = db[key]["threads"]
        thread = threads[int(index)]
        if "addPullRequestReviewThreadReply(" in q:
            thread[3].append(["demo-dev", fields["body"], now()])
        elif "resolveReviewThread(" in q:
            thread[2] = "unresolveReviewThread(" not in q
        else:
            die("unknown thread action")
        change(key, threads=threads)
        print('{"data":{}}')
        sys.exit(0)
    if "mutation" in q:
        die(f"playground gh doesn't know this mutation: {q[:400]}")
    if "headRefOid author{" in q and "number" in fields:
        print(json.dumps(page(f"{fields['owner']}/{fields['name']}#{fields['number']}")))
        sys.exit(0)
    data = {}
    for alias, owner, name, num in re.findall(r'(\w+):\s*repository\(owner:\s*"([^"]+)",\s*name:\s*"([^"]+)"\)\s*\{\s*pullRequest\(number:\s*(\d+)\)', q):
        n = node(f"{owner}/{name}#{num}")
        data[alias] = {"pullRequest": n} if n else None
    if not data:
        if "search(" in q:
            nodes = [node(k) for k, p in db.items() if p["state"] == "OPEN"]
            data = {"search": {"issueCount": len(nodes), "nodes": nodes, "pageInfo": {"hasNextPage": False}}}
        elif "viewer" in q:
            data = {"viewer": {"login": "demo-dev"}}
        else:
            die(f"playground gh doesn't know this query: {q[:400]}")
        log("query", q[:600])
    print(json.dumps({"data": data}))
else:
    die(f"playground gh doesn't know: gh {' '.join(args)}")
