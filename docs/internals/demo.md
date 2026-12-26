---
title: The demo recording
read_before: changing the list's look, or demo/
---

# The demo recording

## Recording

- `demo.gif` in the README is recorded by `demo/record.py`: it writes made-up conversations into a throwaway HOME (never real transcripts)
  - it starts an idle process with a session file for each live one (an orchestrator, a sub-orchestrator under it and their workers, via `launch-parents.json`)
  - it has the waiting one's process run the real `ccs hook permission` with a made-up AskUserQuestion so ccs holds it and draws its menu
  - it gives `!` commands small git repos with made-up history, answers PR lookups with `demo/fake_gh.py`
  - it builds ccs at the latest release tag, drives it with scripted keys in a 140x40 pty and saves `demo/demo.cast`.
- Render with `agg --theme monokai --font-size 14 --idle-time-limit 3 demo/demo.cast demo.gif`; edit `KEYS` to change what it shows, and keep the GIF around 1 to 2 MB.
- A PR that substantially changes what the list looks like (a new pane, popup, section, layout or view, or a key shown in the demo) re-records the GIF in the same PR (`python3 demo/record.py`, then agg, run locally by whoever makes the change, since CI doesn't record), checks every frame for real names or paths, and updates the README's alt text and the feature lists (the README's short one and docs/features.md) to match.
- Colour, wording and fixes that don't change the layout don't count.
- The README's alt text is one short sentence with no square brackets, not even the name of the ] key: an unpaired one ends it early, and GitHub then prints the text and doesn't draw the GIF (`TestReadmeImages`).
