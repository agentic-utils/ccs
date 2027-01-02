#!/usr/bin/env python3
"""A stand-in gh for demo/record.py: answers ccs's PR batch query, the PR
screen's page query (description and conversation) and its files list with
the made-up PRs below, so the demo shows PRs without touching GitHub."""
import json, os, re, sys
from datetime import datetime, timedelta, timezone

PRS = {  # owner/repo#n: (title, state, mergeStateStatus, reviewDecision, rollup, failed check)
    "example/payments-api#812": ("Sort line items before summing", "OPEN", "CLEAN", "APPROVED", "SUCCESS", None),
    "example/payments-api#808": ("Pin the test database image", "MERGED", "UNKNOWN", "APPROVED", "SUCCESS", None),
    "example/payments-api#790": ("Retry webhooks with backoff", "MERGED", "UNKNOWN", "APPROVED", "SUCCESS", None),
    "example/infra#97": ("Lock timeout for migrations", "OPEN", "BLOCKED", "REVIEW_REQUIRED", "PENDING", None),
    "example/web#41": ("Single-column settings on mobile", "OPEN", "BLOCKED", "REVIEW_REQUIRED", "FAILURE", "lint"),
    "example/web#43": ("Dark mode for the settings page", "OPEN", "CLEAN", "APPROVED", "SUCCESS", None),
    "example/web#45": ("Settings page screenshots in the docs", "OPEN", "CLEAN", "REVIEW_REQUIRED", "SUCCESS", None),
}
DRAFTS = {"example/web#45"}

NOW = datetime.now(timezone.utc)
def ago(minutes):
    return (NOW - timedelta(minutes=minutes)).strftime("%Y-%m-%dT%H:%M:%SZ")

# The PR screen's page: (author, description, comments, reviews, threads).
# Comments are (author, body, minutes ago); reviews (author, state, body,
# minutes ago); threads (path, line, resolved, [comments]).
PAGES = {
    "example/web#43": ("demo-dev",
        "Moves the settings page's colours to **theme tokens** and adds a toggle in the header.\n\n"
        "- `theme.css` reads `--bg`, `--fg` and `--accent`\n- the toggle remembers the choice in local storage\n"
        "- light stays the default",
        [("sam-example", "Looks good in Safari too. Could the toggle follow the system setting by default?", 70),
         ("demo-dev", "Good idea: it starts on the system setting now, and the toggle overrides it.", 60)],
        [("sam-example", "APPROVED", "Nice and small. Ship it.", 40)],
        [("src/settings/theme.css", 4, True, [("sam-example", "Is `--accent` dark enough on the dark background?", 65),
                                                ("demo-dev", "Bumped it to pass contrast checks.", 62)])]),
    "example/payments-api#812": ("demo-dev",
        "`test_checkout_total` failed at random: it summed line items in set order.\n\n"
        "- sort line items by SKU before summing\n- a regression test that shuffles the input 100 times",
        [("kim-example", "Confirmed: 50 reruns on CI, all green.", 45)],
        [("kim-example", "APPROVED", "Thanks for the regression test.", 30)],
        [("checkout.py", 3, False, [("kim-example", "Worth a comment on why the order matters?", 35)])]),
    "example/web#41": ("demo-dev",
        "The settings form switches to **one column** under 640px, with the save bar pinned to the bottom.",
        [("ci-bot", "lint: 1 problem in `src/settings/layout.css`", 20)], [], []),
    "example/infra#97": ("demo-dev",
        "The migration now gives up after `lock_timeout = 5s` and retries with backoff, instead of waiting forever.",
        [], [], []),
    "example/web#45": ("demo-dev", "Screenshots of the settings page, light and dark, for the docs.", [], [], []),
}

# Each PR's files: (path, status, patch).
FILES = {
    "example/web#43": [
        ("src/settings/theme.css", "modified",
         "@@ -1,9 +1,15 @@\n :root {\n-  --page: #fff;\n-  --text: #222;\n+  --bg: #ffffff;\n+  --fg: #1f2328;\n+  --accent: #0969da;\n }\n \n+[data-theme=\"dark\"] {\n+  --bg: #0d1117;\n+  --fg: #e6edf3;\n+  --accent: #4493f8;\n+}\n+\n .settings {\n-  background: #fff;\n-  color: #222;\n+  background: var(--bg);\n+  color: var(--fg);\n }"),
        ("src/settings/Header.tsx", "modified",
         "@@ -1,12 +1,20 @@\n import { Title } from \"./Title\";\n+import { useTheme } from \"../theme\";\n \n export function Header() {\n+  const [theme, setTheme] = useTheme();\n   return (\n     <header className=\"settings-header\">\n       <Title>Settings</Title>\n+      <button\n+        aria-label=\"Toggle dark mode\"\n+        onClick={() => setTheme(theme === \"dark\" ? \"light\" : \"dark\")}\n+      >\n+        {theme === \"dark\" ? \"Light\" : \"Dark\"}\n+      </button>\n     </header>\n   );\n }\n@@ -20,4 +28,4 @@ export function Header() {\n export const headerHeight = 56;\n-export const headerShadow = \"0 1px #ddd\";\n+export const headerShadow = \"0 1px var(--fg)\";\n"),
        ("src/theme.ts", "added",
         "@@ -0,0 +1,14 @@\n+import { useEffect, useState } from \"react\";\n+\n+type Theme = \"light\" | \"dark\";\n+\n+export function useTheme(): [Theme, (t: Theme) => void] {\n+  const system = matchMedia(\"(prefers-color-scheme: dark)\").matches ? \"dark\" : \"light\";\n+  const [theme, setTheme] = useState<Theme>(\n+    (localStorage.getItem(\"theme\") as Theme) ?? system,\n+  );\n+  useEffect(() => {\n+    document.documentElement.dataset.theme = theme;\n+    localStorage.setItem(\"theme\", theme);\n+  }, [theme]);\n+  return [theme, setTheme];\n+}"),
    ],
    "example/payments-api#812": [
        ("checkout.py", "modified",
         "@@ -1,6 +1,6 @@\n def total(items):\n-    return sum(i.price for i in items)\n+    return sum(i.price for i in sorted(items, key=lambda i: i.sku))\n"),
        ("tests/test_checkout.py", "modified",
         "@@ -10,3 +10,11 @@ def test_checkout_total():\n     assert total(ITEMS) == 4200\n+\n+\n+def test_checkout_total_any_order():\n+    rng = random.Random(7)\n+    for _ in range(100):\n+        items = ITEMS[:]\n+        rng.shuffle(items)\n+        assert total(items) == 4200\n"),
    ],
    "example/web#41": [
        ("src/settings/layout.css", "modified",
         "@@ -1,4 +1,14 @@\n .settings-form {\n   display: grid;\n   grid-template-columns: 1fr 1fr;\n }\n+\n+@media (max-width: 640px) {\n+  .settings-form {\n+    grid-template-columns: 1fr;\n+  }\n+  .save-bar {\n+    position: sticky;\n+    bottom: 0;\n+  }\n+}\n"),
    ],
    "example/infra#97": [
        ("migrations/run.sh", "modified",
         "@@ -1,3 +1,8 @@\n #!/bin/sh\n-psql \"$DB\" -f migrate.sql\n+for wait in 1 2 4 8 16; do\n+  psql \"$DB\" -c \"SET lock_timeout = '5s'\" -f migrate.sql && exit 0\n+  sleep \"$wait\"\n+done\n+exit 1\n"),
    ],
    "example/web#45": [
        ("docs/settings.md", "modified",
         "@@ -3,3 +3,6 @@\n The settings page keeps your profile, notifications and theme.\n+\n+![Settings, light](img/settings-light.png)\n+![Settings, dark](img/settings-dark.png)\n"),
        ("docs/img/settings-light.png", "added", ""),
        ("docs/img/settings-dark.png", "added", ""),
    ],
}

def watched(key):
    """The PR's record in the watcher state record.py wrote, so every answer agrees with it on the head and times."""
    try:
        with open(os.path.join(os.environ["HOME"], "Library", "Application Support", "ccs", "pr-watch.json")) as f:
            prs = json.load(f)["prs"]
        owner, rest = key.split("/")
        repo, num = rest.split("#")
        return prs[f"https://github.com/{owner}/{repo}/pull/{num}"]
    except (OSError, KeyError, ValueError):
        return {}

def opinions(key, head):
    """Each reviewer's latest verdict, given on the PR's head."""
    reviews = PAGES[key][3] if key in PAGES else []
    return {"totalCount": len(reviews), "nodes": [
        {"author": {"login": a}, "state": s, "commit": {"oid": head}} for a, s, _, _ in reviews]}

def pr(key):
    if key not in PRS:
        return None
    title, state, merge, review, rollup, failed = PRS[key]
    w = watched(key)
    head = w.get("head", "")
    nodes = [{"name": "test", "conclusion": "SUCCESS" if rollup != "PENDING" else ""}]
    if failed:
        nodes.append({"name": failed, "conclusion": "FAILURE"})
    return {"pullRequest": {
        "number": int(key.split("#")[1]), "title": title, "state": state, "isDraft": key in DRAFTS,
        "mergeStateStatus": merge, "reviewDecision": review,
        "headRefOid": head, "headRefName": w.get("head_ref", ""), "baseRefName": w.get("base", ""),
        "createdAt": w.get("created_at", ""), "updatedAt": w.get("updated_at", ""),
        "autoMergeRequest": {"mergeMethod": "MERGE"} if w.get("auto_merge") else None,
        "latestOpinionatedReviews": opinions(key, head),
        "reviewThreads": {"totalCount": 0, "nodes": []},
        "commits": {"nodes": [{"commit": {"statusCheckRollup": {"state": rollup, "contexts": {"nodes": nodes}}}}]},
    }}

def page(key):
    if key not in PAGES:
        return {"data": {"repository": None}}
    author, body, comments, reviews, threads = PAGES[key]
    w = watched(key)
    head = w.get("head", "")
    c = lambda a, b, m: {"author": {"login": a}, "body": b, "createdAt": ago(m)}
    ts = [{"isResolved": res, "isOutdated": False, "path": path, "line": line, "originalLine": line, "diffSide": "RIGHT",
           "comments": {"totalCount": len(cs), "nodes": [c(*x) for x in cs]}} for path, line, res, cs in threads]
    return {"data": {"repository": {"pullRequest": {
        "body": body, "updatedAt": w.get("updated_at", ago(5)), "headRefOid": head,
        "author": {"login": author, "name": "Demo Dev"},
        "latestOpinionatedReviews": opinions(key, head),
        "commits": {"nodes": [{"commit": {"oid": head, "parents": {"totalCount": 0, "nodes": []}}}]},
        "comments": {"totalCount": len(comments), "nodes": [c(*x) for x in comments]},
        "reviews": {"totalCount": len(reviews), "nodes": [
            {"author": {"login": a}, "state": s, "body": b, "submittedAt": ago(m)} for a, s, b, m in reviews]},
        "reviewThreads": {"totalCount": len(ts), "nodes": ts},
    }}}}

def files(key):
    out = []
    for path, status, patch in FILES.get(key, []):
        adds = sum(1 for l in patch.split("\n") if l.startswith("+"))
        dels = sum(1 for l in patch.split("\n") if l.startswith("-"))
        f = {"filename": path, "status": status, "additions": adds, "deletions": dels}
        if patch:
            f["patch"] = patch
        out.append(f)
    return out

args = sys.argv[1:]
if args[:1] == ["api"] and len(args) > 1 and args[1] != "graphql":
    m = re.match(r"repos/([^/]+)/([^/]+)/pulls/(\d+)/files\?.*page=(\d+)", args[1])
    if m and m.group(4) == "1":
        print(json.dumps(files(f"{m.group(1)}/{m.group(2)}#{m.group(3)}")))
    else:
        print("[]")
    sys.exit(0)
query = next((a[len("query="):] for a in args if a.startswith("query=")), "")
fields = dict(a.split("=", 1) for a in args if "=" in a and not a.startswith("query="))
if "latestOpinionatedReviews" in query and "reviewThreads(last:" in query and "number" in fields:
    print(json.dumps(page(f"{fields['owner']}/{fields['name']}#{fields['number']}")))
    sys.exit(0)
data = {}
for alias, owner, name, num in re.findall(r'(p\d+):repository\(owner:"([^"]+)",name:"([^"]+)"\)\{pullRequest\(number:(\d+)\)', query):
    data[alias] = pr(f"{owner}/{name}#{num}")
print(json.dumps({"data": data}))
