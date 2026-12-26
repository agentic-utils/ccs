"""Made-up work for the ccs playground: repos, sessions, conversations and PRs. Nothing here is real."""
import random

GH = "https://github.com/example/"

# --- old conversations: (repo, title, prompt, reply), {n} and {svc} filled per copy
SVC = ["checkout", "billing", "search", "accounts", "emails", "reports", "uploads", "webhooks", "inventory", "pricing"]
OLD = [
    ("payments-api", "Retry policy for {svc}", "the {svc} client gives up after one timeout, can it retry?",
     "It retries now: 5 attempts, exponential backoff from 1s to 16s, with jitter.\n\n| attempt | wait |\n|---|---|\n| 1 | 1s |\n| 2 | 2s |\n| 3 | 4s |\n| 4 | 8s |\n\n```python\nfor wait in backoff(1, 16):\n    try:\n        return send(event)\n    except Timeout:\n        time.sleep(wait)\n```\n\nIt only retries on timeouts and 5xx, never on a 4xx."),
    ("web", "{svc} page loads slowly", "the {svc} page takes 6 seconds to load, why?",
     "Two things:\n\n1. it fetches every row before drawing ({n} rows today)\n2. the date picker pulls in a 400 kB locale bundle\n\nPaging the table brings it to 0.9s. The bundle is worth its own change."),
    ("infra", "Certificate for {svc} expired", "{svc}.example.test shows a certificate warning",
     "The renewal job has failed since a DNS record moved. I re-pointed the record and ran it by hand:\n\n```bash\ncertbot renew --cert-name {svc}.example.test --force-renewal\n```\n\nIt's valid for 90 days again, and the job alerts when it fails now."),
    ("data", "{svc} export is empty", "last night's {svc} export has no rows",
     "The upstream table was renamed on Tuesday, and the export query still joined the old name with a LEFT JOIN, so it failed silently. I pointed it at the new table and made an empty export an error."),
    ("mobile", "Crash on opening {svc}", "the app crashes when you open {svc} offline",
     "`user.plan` is nil when the cache is cold. It falls back to the last known plan now, and there's a test which starts offline.\n\nSee [the crash report](https://example.test/crash/{n})."),
    ("docs", "Rewrite the {svc} guide", "the {svc} guide is out of date, rewrite it",
     "Rewritten as five short pages: overview, set-up, limits, errors, and a worked example. I ran every command in it. Two of them had been wrong since version {n}."),
    ("payments-api", "Flaky test in {svc}", "test_{svc}_total fails about one run in ten",
     "It depends on the order of a set. Sorting the items first makes it stable: 200 shuffled runs, no failures."),
    ("infra", "Disk filling up on {svc}", "the {svc} machine's disk is at 91%",
     "Old container layers: 48 GB of them. I pruned them and added a weekly job.\n\n```bash\ndocker system prune --all --filter 'until=168h'\n```\n\nIt sits at 37% now."),
    ("web", "Keyboard focus in {svc} dialog", "you can't tab out of the {svc} dialog",
     "The focus trap never let go after the dialog closed. Fixed, and Escape closes it now too."),
    ("data", "Backfill {svc} for March", "backfill the {svc} table for March",
     "Done in 31 daily chunks, {n} rows in all, and the counts match the source for every day."),
]

NEEDLE = ("data", "Order search is slow", [
    ("user", "searching orders by customer takes 20 seconds on staging, what's going on?"),
    ("tool", ("Bash", {"command": "psql shop_staging -c 'explain analyze select * from orders where customer_id = 41'"})),
    ("assistant", "The index is fine. The table isn't: it's 82% dead rows after last month's backfill, so every search reads through 60 GB to find 9 GB.\n\n"
                  "| table | size | live | dead |\n|---|---|---|---|\n| orders | 60 GB | 9 GB | 51 GB |\n| order_lines | 14 GB | 13 GB | 1 GB |\n\n"
                  "A plain `VACUUM FULL` would fix it, but it locks the table for about 40 minutes."),
    ("user", "is there a way to shrink it without locking everyone out?"),
    ("assistant", "Yes: `pg_repack` rebuilds the table beside the old one and swaps them at the end, so it only locks for a moment.\n\n"
                  "```bash\npg_repack --dbname=shop_staging --table=orders --jobs=2 --wait-timeout=60\n```\n\n"
                  "It needs about 10 GB free while it runs. On staging it took 12 minutes, and the search went from **20s to 0.3s**."),
    ("user", "brilliant, do the same on production on Sunday"),
    ("assistant", "I've written it up for Sunday morning, with the free-space check first and how to stop it halfway."),
])

# --- live sessions: name: (repo, parent, kind, prompt, reply)
LONG = ("Here's where it stands.\n\n## What I found\n\n- the resize job reads the **whole** file into memory\n- a 40 MB photo needs about 1.2 GB\n- the worker has 1 GB, so it dies and the queue retries it for ever\n\n"
        "## What I changed\n\n```go\nfunc resize(r io.Reader, w io.Writer, width int) error {\n\timg, err := decodeScaled(r, width)\n\tif err != nil {\n\t\treturn fmt.Errorf(\"decode: %w\", err)\n\t}\n\treturn jpeg.Encode(w, img, &jpeg.Options{Quality: 82})\n}\n```\n\n"
        "| photo | before | after |\n|---|---|---|\n| 4 MB | 180 MB | 22 MB |\n| 12 MB | 510 MB | 31 MB |\n| 40 MB | 1.2 GB | 48 MB |\n\nThe [design note](https://example.test/notes/resize) has the rest. Running the full suite now.")
LIVE = {
    "orchestrator": ("@orchestrator", None, "idle", "split the backlog into sessions and keep them moving",
        "Three sub-orchestrators and a few single sessions are running.\n\n| session | doing | state |\n|---|---|---|\n| ccs://session/web-orchestrator | settings and uploads | 4 workers |\n| ccs://session/payments-orchestrator | refunds and webhooks | 4 workers |\n| ccs://session/ci-cache-misses | slow CI | running |\n\n**Needs you:** mobile-settings has three questions, and terraform-drift wants to run an apply."),
    "web-orchestrator": ("@web-orchestrator", "orchestrator", "idle", "look after the web work: settings on mobile, dark mode, uploads, form validation",
        "Launched a session for each. dark-mode is finished and its PR is approved. mobile-settings is waiting for you."),
    "mobile-settings": ("web", "web-orchestrator", "ask", "make the settings page work on mobile",
        "The settings form uses a fixed 960px grid. I can make it one column on small screens, but three things are yours to decide."),
    "dark-mode": ("web", "web-orchestrator", "done", "add dark mode to the settings page",
        "Done: the settings page reads theme tokens, and a toggle sits in the header.\n\nPR: https://github.com/example/web/pull/212, checks passing and approved."),
    "image-uploads": ("web", "web-orchestrator", "busy", "big photos fail to upload, find out why and fix it", LONG),
    "form-validation": ("web", "web-orchestrator", "prose", "validate the sign-up form as people type",
        "It validates each field when you leave it. Validating on every key press is possible too, but it shows an error before you've finished typing an address.\n\nWhich do you want: on leaving the field, or on every key?"),
    "payments-orchestrator": ("@payments-orchestrator", "orchestrator", "idle", "look after refunds, webhooks and the flaky checkout test",
        "All four are running. refund-rounding needs a permission from you."),
    "fix-flaky-checkout": ("payments-api", "payments-orchestrator", "done", "the checkout test is flaky on CI, can you fix it?",
        "Fixed: the line items are sorted before summing, with a regression test that shuffles them 100 times.\n\nPR: https://github.com/example/payments-api/pull/845, green and approved, ready to merge."),
    "refund-rounding": ("payments-api", "payments-orchestrator", "perm", "refunds are a penny out for some currencies",
        "The rounding happens twice. I've fixed the code; now I need to recalculate the test database to check it."),
    "webhook-signatures": ("payments-api", "payments-orchestrator", "busy", "check the signature on incoming webhooks",
        "The handler never compared the signature. Adding a constant-time comparison, and a test with a forged one."),
    "currency-table": ("payments-api", "payments-orchestrator", "busy", "add the 12 missing currencies",
        "Seven have two decimals, four have none and one has three. Adding them with their minor units."),
    "staging-deploy-timeout": ("infra", "orchestrator", "busy", "why did the staging deploy fail last night?",
        "The migration waited for a lock a long report held. Opened https://github.com/example/infra/pull/131 with a lock timeout; its checks are running."),
    "ci-cache-misses": ("infra", "orchestrator", "stuck", "CI takes 25 minutes, make it faster",
        "The cache key includes the date, so it misses every day. Rebuilding once with a fixed key to measure it."),
    "nightly-export": ("data", "orchestrator", "error", "the nightly export is three times bigger than last week",
        "A join on `events` duplicates rows when a customer has two active plans. Writing the fix."),
    "terraform-drift": ("infra", "orchestrator", "perm2", "work out what changed by hand in staging and bring it back",
        "Two firewall rules and a bucket label were changed by hand. The plan puts them back and touches nothing else."),
    "dependency-bumps": ("web", "orchestrator", "idle", "bump the dependencies that are more than a year old",
        "Nine bumped, one PR: https://github.com/example/web/pull/209. It conflicts with main since this morning."),
    "search-relevance": ("data", "orchestrator", "busy", "searching for 'blue shoes' shows socks first",
        "Titles and descriptions weigh the same. Trying a boost of 3 on titles against last week's searches."),
    "docs-refresh": ("docs", "orchestrator", "done", "check every command in the set-up guide still works",
        "All 31 commands run. Four had changed flags, fixed in https://github.com/example/docs/pull/33. The guide is about a third shorter too."),
    "api-pagination": ("payments-api", None, "prose", "the invoices endpoint returns everything at once, add paging",
        "I can page by offset, which is simple but skips rows when invoices are added, or by cursor, which doesn't but can't jump to page 7.\n\nI'd go for the cursor. OK to do that?"),
    "scratch": ("web", None, "idle3d", "what's a good name for a function that both validates and saves?",
        "I'd split it in two: `validate` and `save`. If it has to be one, `saveIfValid` says what happens when it isn't."),
    "archive-old-logs": ("infra", None, "long", "move last year's logs to cold storage, a day at a time",
        "All 365 days are moved, and the counts match."),
    "logo-sizes": ("web", None, "new", None, None),
}

ASK = {"questions": [
    {"question": "Where should the settings page switch to one column?", "header": "Breakpoint", "multiSelect": False, "options": [
        {"label": "640px (Recommended)", "description": "Phones only; tablets keep two columns"},
        {"label": "768px", "description": "Phones and small tablets"},
        {"label": "1024px", "description": "Every tablet, landscape included"}]},
    {"question": "Which sections should start folded on a phone?", "header": "Folded", "multiSelect": True, "options": [
        {"label": "Notifications", "description": "The longest: 22 switches"},
        {"label": "Billing", "description": "Rarely opened"},
        {"label": "Danger zone", "description": "Delete account and friends"}]},
    {"question": "Where does the save bar go?", "header": "Save bar", "multiSelect": False, "options": [
        {"label": "Pinned to the bottom (Recommended)", "description": "Always in reach, covers 56px of the page"},
        {"label": "End of the form", "description": "Nothing covered, but a long scroll away"}]}]}
ASK2 = {"questions": [{"question": "The new index needs 4 GB while it builds. When should it run?", "header": "When", "multiSelect": False, "options": [
    {"label": "Tonight (Recommended)", "description": "Quiet, and the export has finished by 02:00"},
    {"label": "Now", "description": "Searches may be slow for ten minutes"}]}]}

# --- PRs: repo, number, title, session, kind
PRS = [
    ("web", 212, "Dark mode for the settings page", "dark-mode", "ready"),
    ("payments-api", 845, "Sort line items before summing", "fix-flaky-checkout", "ready"),
    ("docs", 33, "Set-up guide: fix four commands", "docs-refresh", "ready"),
    ("web", 215, "Smaller logo files", "scratch", "ready_fails"),
    ("data", 77, "Alert on an empty export", "nightly-export", "ready"),
    ("infra", 128, "Weekly prune of old container layers", None, "ready"),
    ("web", 210, "Single-column settings on mobile", "mobile-settings", "failing"),
    ("web", 214, "Stream photos instead of loading them whole", "image-uploads", "pending"),
    ("web", 209, "Bump nine old dependencies", "dependency-bumps", "conflict"),
    ("web", 216, "Validate the sign-up form on blur", "form-validation", "review"),
    ("payments-api", 846, "Round refunds once, at the end", "refund-rounding", "failing"),
    ("payments-api", 847, "Check webhook signatures", "webhook-signatures", "pending"),
    ("payments-api", 848, "Twelve missing currencies", "currency-table", "draft"),
    ("payments-api", 840, "Cursor paging for invoices", "api-pagination", "draft"),
    ("payments-api", 838, "Log the request id on every error", None, "changes"),
    ("infra", 131, "Lock timeout for migrations", "staging-deploy-timeout", "pending"),
    ("infra", 132, "Fixed cache key for CI", "ci-cache-misses", "failing"),
    ("infra", 133, "Undo hand-made firewall changes", "terraform-drift", "review"),
    ("infra", 125, "Rotate the staging certificates monthly", None, "auto"),
    ("data", 78, "Title boost for search", "search-relevance", "draft"),
    ("data", 79, "Deduplicate events before the join", "nightly-export", "review"),
    ("data", 74, "Drop the unused March tables", None, "conflict"),
    ("mobile", 51, "Open billing offline", None, "review"),
    ("mobile", 52, "Bigger tap targets in the menu", None, "failing"),
    ("mobile", 53, "Remove the old onboarding", None, "changes"),
    ("docs", 34, "Limits page", None, "review"),
    ("docs", 35, "Glossary", None, "draft"),
    ("web", 201, "Cache the locale bundle", None, "merged"),
    ("web", 203, "Escape closes dialogs", None, "merged"),
    ("payments-api", 839, "Retry on timeouts and 5xx", "fix-flaky-checkout", "merged"),
    ("infra", 127, "Alert when a renewal fails", None, "merged"),
    ("docs", 30, "Worked example for webhooks", "docs-refresh", "merged"),
]
KINDS = {  # merge, review, rollup, failed, draft
    "ready": ("CLEAN", "APPROVED", "SUCCESS", [], False), "ready_fails": ("CLEAN", "APPROVED", "SUCCESS", [], False),
    "failing": ("BLOCKED", "REVIEW_REQUIRED", "FAILURE", ["lint"], False), "pending": ("BLOCKED", "REVIEW_REQUIRED", "PENDING", [], False),
    "conflict": ("DIRTY", "REVIEW_REQUIRED", "SUCCESS", [], False), "review": ("BLOCKED", "REVIEW_REQUIRED", "SUCCESS", [], False),
    "draft": ("DRAFT", "REVIEW_REQUIRED", "SUCCESS", [], True), "changes": ("BLOCKED", "CHANGES_REQUESTED", "SUCCESS", [], False),
    "auto": ("BLOCKED", "APPROVED", "PENDING", [], False), "merged": ("UNKNOWN", "APPROVED", "SUCCESS", [], False)}


LONG_BODY = """Refunds were rounded per line, so a refund of many small lines could be a cent or two away from what was paid.

## Why

An order with 30 lines at 0.333 each was charged 9.99 and refunded 9.90. Support has been correcting these by hand, about four a week.

## What changes

- amounts stay as fractions until the refund is written
- the total is rounded once, half to even
- the lines carry the difference, on the largest line
- the receipt shows the same figures as the refund

## What stays the same

1. refunds of a single line
2. the format of the webhook
3. anything refunded before today

## How the difference is shared

| lines | before | after |
|---|---|---|
| 1 | 9.99 | 9.99 |
| 3 | 9.98 | 9.99 |
| 30 | 9.90 | 9.99 |

```python
def refund_total(lines):
    exact = sum(Fraction(line.amount) for line in lines)
    return round_half_even(exact, places=2)
```

## Rolling it out

- behind the `refund-rounding` flag, off at first
- on for the demo shop for a day
- then for everyone, with the old path kept for a week

## Checked

- a test for each row of the table above
- a run over last month's made-up orders: 1,204 refunds, 31 differ, each by the cent that was missing
- the receipt page by eye, in both themes

The design is in [the notes on rounding](https://example.com/notes/rounding).
"""


def long_history():
    """A few days of remarks, the newest a minute old."""
    ask = ["Which way does a tie go?", "Is the flag read once per request?", "What happens to a refund that is half done when the flag changes?",
           "Could the largest line be a discount?", "Does the receipt need a new template?", "Is 31 of 1,204 about what you expected?"]
    say = ["Half to even, as the ledger does.", "Once, at the start, so one request never mixes the two.", "It keeps the way it started with; the choice is stored on the refund.",
           "No, discounts are left out before the lines are ranked.\n\n- they are negative\n- so they would never be the largest anyway", "No, the figures come from the same place.",
           "Yes. Most orders have fewer than three lines, and those were right already."]
    out = []
    for i in range(24):
        out.append([["kim-example", "sam-example"][i % 2], ask[i % 6], 5000 - i * 200])
        out.append(["demo-dev", say[i % 6], 4920 - i * 200])
    return out + [["sam-example", "Read it again from the top: this is the last question I had. See https://example.com/notes/rounding too.", 1]]


def every_kind_of_thread():
    """Review threads of each kind GitHub has: a fifth part says what differs from one on a new line."""
    long = ("I would rather this lived with the other money helpers. Two reasons:\n\n- the invoice page needs the same rule next month\n- `total` is easier to read when it only adds up\n\n"
            "Something like:\n\n```ts\nexport function halfToEven(n: number) {\n  const f = Math.floor(n);\n  return n - f === 0.5 ? f + (f % 2) : Math.round(n);\n}\n```\n\nNot blocking, but it is cheaper now than after three more callers.")
    return [
        ["src/app.ts", 4, False, [["sam-example", "Did anything rely on the old order here?", 700]], {"side": "LEFT"}],
        ["src/app.ts", 6, False, [["kim-example", long, 600], ["demo-dev", "Fair. I will move it in this PR.", 590]], {"start": 4}],
        ["src/app.ts", 31, False, [["sam-example", "This still adds the fee twice when there is a coupon.", 650]],
         {"outdated": True, "hunk": "@@ -28,4 +28,5 @@ export function fees(order) {\n   const base = order.fee;\n   if (order.coupon) {\n-    return base;\n+    return base + order.fee;\n   }"}],
        ["src/app.ts", 12, True, [["kim-example", "Typo: recieve.", 900], ["demo-dev", "Fixed.", 880]], {"outdated": True, "hunk": "@@ -12 +12 @@\n+  // recieve the lines in any order"}],
        ["test/app.test.ts", 1, False, [["sam-example", "Could this file sit beside the code it tests, like the others?", 500]], {"whole_file": True}],
        ["src/round.ts", 11, False, [["kim-example", "Half up here and half to even in the ledger: which one is right?", 400]],
         {"outdated": True, "hunk": "@@ -10,2 +10,2 @@\n   const c = n * 100;\n+  return Math.round(c);"}],
        ["fixtures/orders.json", 1, False, [["sam-example", "Are these made up? They must not be real orders.", 300]], {"whole_file": True}],
        ["src/coupons.ts", 7, False, [["kim-example", "You said this file goes in another PR. Which one?", 200]],
         {"outdated": True, "hunk": "@@ -0,0 +6,2 @@\n+export const COUPONS = load();\n+export const EXPIRED = COUPONS.filter(old);"}]]


def pr_page(repo, title, kind):
    body = (f"{title}.\n\n## Why\n\nIt came up twice last week, and the workaround is easy to forget.\n\n## What changes\n\n"
            "- the behaviour is the same for everything else\n- a test covers the case that failed\n\n## Checked\n\nRan it by hand on staging, and the suite passes.")
    comments = [["sam-example", "Does this change anything for people on the old version?", 95], ["demo-dev", "No, they keep what they have until they update.", 80]]
    reviews = {"ready": [["sam-example", "APPROVED", "Small and clear. Ship it.", 40]], "ready_fails": [["kim-example", "APPROVED", "", 30]],
               "auto": [["kim-example", "APPROVED", "", 20]], "merged": [["kim-example", "APPROVED", "", 3000]],
               "changes": [["kim-example", "CHANGES_REQUESTED", "This logs the whole request, address included. Only the id, please.", 50]]}.get(kind, [])
    threads = [["src/app.ts", 5, kind != "changes", [["kim-example", "Worth a comment on why this is sorted?", 60], ["demo-dev", "Added.", 45]]]]
    files = [["src/app.ts", "modified", "@@ -1,7 +1,9 @@\n import { load } from \"./load\";\n \n export function total(items) {\n-  return items.reduce((a, i) => a + i.price, 0);\n+  // sorted: float sums depend on the order\n+  const sorted = [...items].sort((a, b) => a.sku.localeCompare(b.sku));\n+  return sorted.reduce((a, i) => a + i.price, 0);\n }\n \n"],
             ["test/app.test.ts", "added", "@@ -0,0 +1,8 @@\n+import { total } from \"../src/app\";\n+\n+test(\"any order gives the same total\", () => {\n+  for (let i = 0; i < 100; i++) {\n+    expect(total(shuffle(ITEMS))).toBe(4200);\n+  }\n+});\n"]]
    if title in ("Round refunds once, at the end", "Validate the sign-up form on blur"):  # a long history, the first with a long description too
        comments = long_history()
        reviews = [["kim-example", "COMMENTED", "Reads well. Two small things below.", 3000], ["sam-example", "COMMENTED", "Looked at the tests only.", 1500]]
        threads += [["src/app.ts", 6, True, [["sam-example", "Is this a copy?", 2500], ["demo-dev", "Yes, so the caller's list keeps its order.", 2400]]],
                    ["test/app.test.ts", 4, False, [["kim-example", "A hundred rounds is a lot for CI.", 2900], ["demo-dev", "It takes 3 ms.", 2800], ["kim-example", "Then keep it, but say so in a comment.", 30]]]]
        if title.startswith("Round"):
            body = LONG_BODY
            threads += every_kind_of_thread()
            files += [["src/legacy/rounding.ts", "renamed", "@@ -10,3 +10,3 @@ export function cents(n) {\n   const c = n * 100;\n-  return Math.round(c);\n+  return halfToEven(c);\n }", "src/round.ts"],
                      ["fixtures/orders.json", "added", ""]]
    return body, comments, reviews, threads, files


def busy_plan(rounds=12):
    steps = [(2, "tool", "Bash", {"command": "npm test -- --watch=false", "description": "Run the tests"})]
    cmds = [("Read", {"file_path": "src/app.ts"}), ("Bash", {"command": "rg -n 'TODO|FIXME' src", "description": "Look for loose ends"}),
            ("Edit", {"file_path": "src/app.ts", "old_string": "a", "new_string": "b"}), ("Bash", {"command": "make test", "description": "Run everything"})]
    says = ["Two tests fail, both about the old behaviour. Updating them.", "That narrows it down: only the second call is slow.",
            "Better. Checking the edge cases now.", "One more place does the same thing; changing it too."]
    for i in range(rounds):
        steps += [(random.randint(15, 40), "result", "ok"), (random.randint(3, 9), "say", random.choice(says)), (4, "tool", *random.choice(cmds))]
    return steps + [(20, "result", "ok"), (5, "say", "Finished. Everything passes, and the PR is up to date."), (0, "end")]


def long_turns(ask, reply, n=1500):
    """A conversation of a few thousand messages."""
    out = [("user", ask)]
    for i in range(1, n + 1):
        out += [("tool", ("Bash", {"command": f"./archive.sh day-{i}"})), ("assistant", f"Day {i} is moved.\n\n" + {
            0: f"| file | size |\n|---|---|\n| api-{i}.log | {i} MB |\n| web-{i}.log | {i * 2} MB |",
            1: f"```bash\n./archive.sh --verify day-{i}\n```\n\nThe counts match.",
            2: "- api checked\n- web checked\n- **billing** checked, with one odd line: `naïve café 日本語 ✓ 👍`",
            3: "It took longer than the others because the network was busy, so I let the copy run at half speed and checked the sums twice before removing anything. " * 3}[i % 4])]
        if i % 5 == 0:
            out.append(("user", f"carry on with the next five, {i} done so far"))
    return out + [("user", "how far are we?"), ("assistant", reply)]


def decisions():
    """What was decided, newest first: ago is in hours."""
    opt = lambda label, desc="", chosen=False, rec=False: {"label": label, "description": desc, **({"chosen": True} if chosen else {}), **({"recommended": True} if rec else {})}
    you, agent = {"by": "user", "via": "tab"}, {"by": "agent", "via": "logged"}
    out = [
        {**you, "ago": 1, "session": "dark-mode", "title": "Default theme: Follow the system", "question": "Which theme should the settings page start with?",
         "context": "The page has tokens for both now, and new visitors have no saved choice.",
         "options": [opt("Follow the system", "What most sites do", True, True), opt("Always light", "What people see today"), opt("Always dark")]},
        {**agent, "ago": 2, "session": "image-uploads", "title": "Decode photos at the target size instead of raising the worker's memory", "subject": "Big photos run the worker out of memory",
         "why": "A 40 MB photo needs 1.2 GB decoded whole and 48 MB scaled, so more memory only moves the limit.", "options": [opt("Decode scaled", chosen=True), opt("4 GB workers"), opt("Refuse photos over 20 MB")]},
        {**you, "ago": 3, "session": "docs-refresh", "title": "Merge now", "question": "docs#33 is green and approved. Merge it?", "options": [opt("Merge now", "", True, True), opt("Wait")]},
        {**you, "ago": 5, "session": "refund-rounding", "title": "Rounding: half to even", "question": "Which rounding do refunds use?", "context": "The two halves of the code disagree by a penny for amounts ending in 5.",
         "options": [opt("Half up", "What the invoices say"), opt("Half to even", "What the bank does", True)], "why": "The bank's statement is what customers compare it with."},
        {**you, "ago": 6, "session": "mobile-settings", "title": "Folded: Notifications, Billing", "question": "Which sections start folded on a phone?",
         "options": [opt("Notifications", "22 switches", True), opt("Billing", "Rarely opened", True), opt("Danger zone")]},
        {**you, "ago": 26, "session": "staging-deploy-timeout", "title": "Lock timeout: 20 seconds, then give up and say which query holds it", "question": "How long may a migration wait for a lock?", "options": [opt("5 seconds"), opt("1 minute")],
         "other": "20 seconds, then give up and say which query holds it. If it fails three nights running, tell me instead of trying again, and never kill the report.", "link": GH + "infra/pull/131"},
        {**agent, "ago": 27, "session": "ci-cache-misses", "title": "Key the cache on the lock file alone", "why": "The date made it miss every day.", "link": GH + "infra/pull/132"},
        {**agent, "ago": 30, "session": "archive-old-logs", "title": "Verify each day before deleting it, though it doubles the time", "why": "Nothing else keeps these logs."},
        {**agent, "ago": 31, "session": "retired-session", "title": "Drop the 32px logo", "why": "Nothing links to it."},
    ]
    subjects = ["the search page", "the export", "the sign-up form", "the refund email", "the nightly job", "the price table", "the API limits", "the crash report"]
    names = [n for n, v in LIVE.items() if v[2] != "new"]
    for i in range(70):
        s = subjects[i % len(subjects)]
        if i % 3:
            out.append({**you, "ago": 40 + i * 17, "session": names[i % len(names)], "title": f"Rollout: {'Slowly' if i % 2 else 'At once'}", "question": f"How should the change to {s} go out (batch {i})?",
                        "options": [opt("Slowly", "A tenth of people a day", bool(i % 2), True), opt("At once", "Everyone on Monday", not i % 2)]})
        else:
            out.append({**agent, "ago": 40 + i * 17, "session": names[i % len(names)], "title": f"Keep the old name for {s} (batch {i})", "why": "Three other services read it by that name, and renaming it would need all of them changed on the same day."})
    return out
