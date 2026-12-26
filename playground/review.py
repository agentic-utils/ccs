#!/usr/bin/env python3
"""Has other agents use ccs hands-on and report what is hard, confusing or wrong.
One practice copy, brief and reviewer per area; docs/internals/ux-reviews.md says how to use it.

  review.py up --ccs BIN     start a copy per area and prove each is isolated
  review.py briefs           write each reviewer's brief, to read or give to an agent yourself
  review.py agy [AREA...]    run a headless agy per area, all at once; needs its owner's go
  review.py down             stop the copies; the reports stay

Everything is written to --out (default /private/tmp/ccs-ux-review): <area>/brief.txt, <area>/answer.md and pictures."""
import argparse, json, os, subprocess, sys
from concurrent.futures import ThreadPoolExecutor

HERE = os.path.dirname(os.path.abspath(__file__))
PLAY = os.path.join(HERE, "play.py")

# area: (columns, rows of the terminal, light theme, what to try)
AREAS = {
    "main": (190, 54, False, "The main screen: is the space well used at this size? List width, long names, the empty area under short conversations, what the eye goes to first, whether states can be told apart at a glance, alignment, borders, the top two rows. Resizing (^T W, dragging) and hiding (^T L) the list, details (^X F), steps (^T S), the real pane (^T P), folds and pins."),
    "asks": (190, 54, False, "A busy morning: every kind of held question (single choice, several, Other, notes, the review step), permission prompts, Tab from one to the next, what needs you (^Y), messages to several sessions, stuck and failed sessions, ^T H, notifications (^T R) and auto-focus (^T A)."),
    "prs": (190, 54, False, "Pull requests from start to finish: find the one that has waited longest, read it and its diff, comment on a line, request changes, approve another, merge several together, and find out why one can't be merged. Use ^G, ^O's PRs tab and ^Y, and say whether they feel like one product."),
    "sessions": (190, 54, False, "Looking after sessions: new, rename, restart, kill, wrap up, switch agent, fork, prune, delete and the bin, undo, ! and / commands, long output, the very long conversation archive-old-logs, copying text with the mouse."),
    "light": (190, 54, True, "The light theme: do the main tasks of the list, the preview, questions, ^G and the popups in it. Contrast, selected rows, popups over content, what stands out, whether colour alone carries meaning, and every label and message read as someone new would."),
    "records": (190, 54, False, "Finding and records: search words and filters, stepping through hits, ^O's tabs, ^T D decisions and sending one back (^X B), ^T E usage, ^L, ^T F, ? help, plus the command line (sessions, decisions, usage, stats, prs, claims, --help) read at this width."),
    "first": (140, 46, False, "A first morning with ccs. You have never seen it. Work out what each session is doing and which ones need you, and deal with them one at a time until nothing does. Then get back to a session you were reading earlier. Does each step tell you what happened and what to do next?"),
    "mouse": (120, 41, False, "Mouse only, as far as it goes, then mixed with the keyboard. Select, scroll, open, resize the list, use popups, drag to select text, click links, folds and headers. Where does a click do nothing, or something you didn't expect?"),
    "small": (80, 25, False, "A small window. Do a normal hour's work: find a session by something said in it, read its long conversation, answer a question with your own words and a note, message a busy session, start a new one and stop another. Watch for text cut off, hints missing, popups that hide what they are about, and slowness."),
}
USUAL = ["main", "asks", "prs", "sessions", "light", "records"]

BRIEF = """You are trying out ccs, a terminal app that lists, watches and answers coding agent sessions (Claude Code, Codex, Gemini). Use it hands-on, the way a person at a keyboard would, and report what makes it hard, confusing or wrong. This is a review only: change no code.

HOW TO USE IT
You have a practice copy of ccs already running at {cols}x{rows}, filled with made-up sessions and pull requests. Nothing in it is real, so press anything: merge, delete, kill, send. Drive it ONLY with these commands, exactly in this form (one per call, no pipes, no `cd`, nothing chained). They need a tmux socket, so run them outside your own terminal sandbox if it blocks them; they are already allowed:
  {play} keys C-t y              press keys and print the screen (tmux names: Enter, Escape, Tab, BTab, Up, Down, Left, Right, PPage, NPage, Space, BSpace, S-Down, C-x, M-Left)
  {play} keys -l 'some text'     type text
  {play} look                    print the screen
  {play} look {dir}/a.png --font 30{light}   draw the screen; then open the picture. Look at pictures often: colour, weight, alignment and empty space are half of this review. The font is a stand-in, so don't judge it
  {play} mouse click 20 8        also: right, wheel-up, wheel-down X Y [times], drag X1 Y1 X2 Y2 (cells from 1)
  {play} inside -- ccs sessions  run a ccs command inside the copy
Chords: ^X then a key acts on the selected session, ^T then a letter is a view or setting; `?` lists every key. Opening a session switches the copy's screen to that session's own window; get back with: {play} inside -- tmux select-window -t work:ccs
Do not run ccs, tmux, gh, git or claude in any other way, and use no MCP tools: those reach the user's real sessions. If a command is refused, don't look for a way round it; say so in the report.

THE SIZE MATTERS
Judge {cols}x{rows} as a place to spend the day. Take your time: at least 8 complete tasks from start to finish and at least 12 pictures.

YOUR AREA
{area}

HOW TO JUDGE
- Set yourself real tasks and do them without reading docs or help first. Note where you hesitated, guessed wrong or were surprised BEFORE you look up the answer. That first reaction is the most valuable thing you can give.
- Then test the odd cases.
- Reproduce each finding twice before reporting it. If you can't, leave it out or say so.
- Ignore what comes from the practice set-up: the stand-in agents answer with canned text, there is no network ("update check failed"), no clipboard, no browser, every session's model or context figure may be missing or odd, and only a few GitHub calls work.
- Chosen on purpose, so only argue with strong evidence: single keys act now while chords change things that stay; few y/n questions; newest-started-first order; one orchestrator at the top; Tab goes to what needs you.
{known}- Matters of layout and looks are welcome: say what you would do instead, with a small text sketch where it helps.

REPORT
Your final answer is the report itself, in Markdown: at most eight findings, most important first. For each: what you were trying to do, the exact keys, what the screen showed (quote it), why it hurts, the smallest change that would fix it, whether it is a bug, confusing or a matter of taste, and how sure you are. Fewer, solid findings beat many small ones. Then two or three things that work well, and a short list of what you tried and what you didn't get to.
"""


def play(area, *a, **kw):
    return subprocess.run([sys.executable, PLAY, "--copy", copy(area), *a], capture_output=True, text=True, **kw)


def copy(area):
    return "r" + area


def each(areas, f):
    with ThreadPoolExecutor(len(areas)) as pool:
        for line in pool.map(f, areas):
            print(line)


def up(a):
    def one(area):
        cols, rows, light, _ = AREAS[area]
        r = play(area, "up", "--ccs", a.ccs, "--cols", str(cols), "--rows", str(rows), *(["--light"] if light else []))
        if r.returncode:
            return f"{area}: didn't start: {r.stderr.strip()}"
        p = play(area, "prove")
        bad = [l for l in p.stdout.splitlines() if not l.startswith("ok")]
        return f"{area}: up and isolated" if not p.returncode else f"{area}: NOT ISOLATED, don't use it: {bad or p.stderr.strip()}"
    each(a.areas, one)


def briefs(a):
    known = ""
    if a.known:
        with open(a.known) as f:
            known = "- Already known or being fixed, so don't report: " + " ".join(f.read().split()) + "\n"
    for area in a.areas:
        cols, rows, light, what = AREAS[area]
        d = os.path.join(a.out, area)
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, "brief.txt"), "w") as f:  # one row is the copy's tmux status line
            f.write(BRIEF.format(cols=cols, rows=rows - 1, play=f"python3 {PLAY} --copy {copy(area)}", dir=d, light=" --light" if light else "", area=what, known=known))
        print(os.path.join(d, "brief.txt"))


def agy(a):
    briefs(a)

    def one(area):
        d = os.path.join(a.out, area)
        cmd = f"python3 {PLAY} --copy {copy(area)}"
        with open(os.path.join(d, "settings.json"), "w") as f:  # for this run only: agy's own settings aren't touched
            json.dump({"permissions": {"allow": [f"command({cmd} {c})" for c in ("keys", "look", "mouse", "inside")]}, "trustedWorkspaces": [d],
                       "toolPermission": "proceed-in-sandbox", "enableTerminalSandbox": True, "notifications": False}, f, indent=1)
        with open(os.path.join(d, "brief.txt")) as f:
            brief = f.read()
        with open(os.path.join(d, "answer.md"), "w") as out, open(os.path.join(d, "err.log"), "w") as err:
            try:
                r = subprocess.run(["agy", "--settings", os.path.join(d, "settings.json"), "-p=" + brief], cwd=d, stdin=subprocess.DEVNULL, stdout=out, stderr=err, timeout=a.minutes * 60)
                end = f"exit {r.returncode}"
            except subprocess.TimeoutExpired:
                end = f"stopped after {a.minutes} minutes"
        with open(os.path.join(d, "answer.md")) as f:
            return f"{area}: {end}, {len(f.read().split())} words in {d}/answer.md"
    each(a.areas, one)


def down(a):
    each(a.areas, lambda area: f"{area}: {play(area, 'down').stdout.strip()}")


p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
s = p.add_subparsers(dest="cmd", required=True)
for name, f in (("up", up), ("briefs", briefs), ("agy", agy), ("down", down)):
    c = s.add_parser(name)
    c.set_defaults(run=f)
    c.add_argument("areas", nargs="*", metavar="AREA", help=f"any of {', '.join(AREAS)}; default {' '.join(USUAL)}")
    c.add_argument("--out", default="/private/tmp/ccs-ux-review")
    if name == "up":
        c.add_argument("--ccs", required=True, help="the ccs to try, from a release's download and not a checkout")
    if name in ("briefs", "agy"):
        c.add_argument("--known", help="a file of what's known or being fixed, which reviewers then leave out")
    if name == "agy":
        c.add_argument("--minutes", type=int, default=60)
if __name__ == "__main__":
    a = p.parse_args()
    a.areas = a.areas or USUAL
    if unknown := set(a.areas) - set(AREAS):
        p.error(f"no such area: {', '.join(sorted(unknown))}")
    a.out = os.path.abspath(a.out)
    a.run(a)
