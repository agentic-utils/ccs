---
title: Reviews of how ccs is to use, by other agents
read_before: having Codex, agy or Claude try ccs as a person would, or changing playground/
---

# Reviews of how ccs is to use, by other agents

An agent uses a practice copy of ccs like a person at a keyboard and reports what got in its way. It finds what tests don't: hints that name the wrong key, two screens that disagree, text cut off at a real window's size.

## What it runs on

- [playground/](../../playground/README.md) is ccs with a throwaway home, about 20 made-up live sessions, 300 old ones and 30 PRs, in a sandbox that can't reach the real home, network, tmux, `gh` or sessions. The README has its commands.
- `playground/review.py` holds the areas and the brief, starts a copy per reviewer, and runs agy. Change the brief there when a lesson below changes.
- Run `prove` before the first key in every copy (`review.py up` does), and check from outside that `ccs sessions` lists none of the made-up sessions.
- Never point a reviewer at the user's own ccs, tmux or sessions, not even to look.
- Try a release's download, not a checkout, so a finding names a version. `gh release download <tag>`, checked against `checksums.txt`.

## Running one

```bash
cd playground
python3 review.py up --ccs /path/to/ccs
python3 review.py briefs --known known.txt   # read one before you send any
python3 review.py agy --known known.txt      # or give the briefs to Codex or Claude
python3 review.py down
```

- One reviewer, one copy, one area. Six at once is fine on a laptop; two reviewers in one copy undo each other's work.
- Use the size the owner really works at, taken from their terminal and not guessed. A second round at 190x53 found problems that rounds at 80x24 to 170x50 hadn't. One row goes to the copy's tmux status line, so 190x53 is `--rows 54`.
- Cover the other sizes now and then: `first`, `mouse` and `small` are areas too.
- Give each round a `--known` file: what is being fixed, what was turned down, what was chosen on purpose. Without it reviewers spend their few findings on the same things again.
- Ask for pictures and check that they were made (`*.png` in the area's folder). Text alone misses colour, weight, alignment and empty space.
- Ask for at least 8 whole tasks and 12 pictures. Codex's first review had no such minimum, took four minutes and stayed shallow.
- Ask for the first reaction before the reviewer reads any help. It shows what a new user meets, which can't be had back once the help is read.
- Ask for the exact keys, the quoted screen, the smallest fix, and bug, confusing or taste. That is what makes a finding quick to check.

## Each agent

- **agy** (Gemini): one headless `agy -p=<brief>` per area, with stdin from `/dev/null` and its own `--settings` file, so the user's settings aren't touched.
  - Its answer is the report, so nothing needs collecting. Expect about 2,000 to 3,000 words each.
  - Its sandbox blocks the tmux socket, so the brief tells it to run the play.py commands outside it. The settings file allows only `keys`, `look`, `mouse` and `inside` of its own copy. Ask the user before giving it that, each time they haven't asked for the review themselves.
  - Strong on layout, wording and two screens disagreeing, with sketches of what it would do instead.
- **Codex**: one interactive session (`ccs launch --codex`) that starts a subagent per copy, given all the briefs and where to write one report.
  - It may run fewer subagents at once than you asked for, so it takes longer than one area does.
  - Tell it to repeat each finding itself and not to take a subagent's word.
  - Strong on measuring, such as the contrast of each colour from the pictures (4.5:1 is the target), and on odd cases.
  - Inside its sandbox `sandbox-exec` can't start, so commands in the copy go through `inside`, never `run`.
- **Claude**: drives a copy itself, a screen at a time. Best for checking the others' findings and for trying a change before and after, at the owner's size.
- Use more than one kind. They notice different things, and what two reviewers find separately is worth fixing first.

## Before anything is fixed

- A report is a claim. Reproduce the serious findings on a fresh copy of the newest release, side by side, each in its own copy: main moves on while reviewers work, and some are fixed already.
- Suspect the practice copy first. Badly made content has passed for bugs in ccs: a table with no blank line before it, a decision titled with an option's label, sessions with no recorded model. Fix `content.py` or the stand-in when it does.
- Drop what you can't reproduce in two tries, or hand it on marked as doubted.
- Sort the rest:
  - a bug, or two screens that disagree: fix it
  - a change to what a key does, or how a main screen looks: put it to the owner first, saying what happens today, with a recommendation
  - a new feature: list it for the owner
  - a matter of taste: list it, don't change it
- Give one session the fixes, not one per finding, with three lists: reproduced, worth checking, and left out with the reason. Small PRs, failing test first.
- Look at each fix by eye in a copy at the owner's size, dark and light. A passing test doesn't show that a screen reads well.
- Tell the owner what was turned down and why, not only what was fixed.

## Afterwards

- `review.py down`, then check that no `/private/tmp/ccsplay*` of yours is left. Stop a stray run by its process id, never by a name pattern: other sessions' command lines hold the same words.
- Copy reports you want to keep out of `/private/tmp`: a restart clears it. They can quote only made-up content, so they are safe to share.
