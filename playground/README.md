# ccs playground

Runs ccs against made-up sessions and pull requests, so you can press any key without touching real ones. It has a throwaway home folder (`/private/tmp/ccsplay`), two tmux servers of its own, and stand-ins for `claude` and `gh`, all inside macOS's `sandbox-exec`. It needs `cc` for the practice terminal retry, `tmux`, and `agg` to draw pictures.

```
python3 play.py up --ccs /path/to/ccs   # start; --cols 190 --rows 54, --light, --no-color, --calm
python3 play.py up --empty              # alternative start without sessions, settings, hooks or PRs
python3 play.py prove                   # check that nothing real is reachable: run this before the first key
python3 play.py keys C-t y              # press keys; -l types text, -q doesn't print the screen
python3 play.py look                    # print the screen; look out.png draws it
python3 play.py look out.png --font 30  # draw it at Retina size (3456 across for 190 columns)
python3 play.py mouse click 20 8        # click, right, wheel-up, wheel-down or drag, in cells from 1
python3 play.py run -- ccs sessions     # run a command inside
python3 play.py inside -- ccs sessions  # the same, for a caller already in a sandbox (Codex, agy)
python3 play.py down                    # stop it and remove the home folder
```

Several can run at once: put `--copy 2` (any short suffix) straight after `play.py`, or set `CCSPLAY=2`, on every command. That one lives in `/private/tmp/ccsplay2`.

`up` refuses while the home folder exists, so run `down` first. Every key pressed is logged in `/private/tmp/ccsplay/logs/keys.log`.

- `content.py`: the made-up sessions, conversations and pull requests
- `fake_claude.py`: a stand-in for Claude Code that writes real-looking transcripts, asks questions and answers messages
- `fake_gh.py`: a stand-in for `gh`
- `review.py`: starts a copy per reviewer, writes their briefs and runs them, for a review of how ccs is to use ([how and why](../docs/internals/ux-reviews.md))

The process table can't be hidden from the outside, so nothing here may look like a session to your real ccs. The stand-ins run as `bin/stand-in`, and only the playground's own `ps` calls them `claude`. `prove` checks it from outside. If you change how sessions start, also run your real `ccs sessions` and check that none of the made-up ones are in it.

### Picture tour

From this directory run `uv run --no-project --with playwright python tour.py --copy demo pictures`. Use a fresh copy name and output folder. It needs Playwright’s installed Chromium headless shell, or pass `--browser` with a Chromium executable. Pass `--ccs` to try a particular build.

It saves sessions, PRs and help at 190×54 and 80×24 in dark and light, plus both browser themes. Each copy passes `prove` before the first key and again before the browser opens its private link.

### Browser practice

For a dedicated practice port, build from the repository root with
`go build -o /private/tmp/ccs-practice .`.
Run `python3 playground/play.py --copy e1 up --web-port 37468 --ccs /private/tmp/ccs-practice`.
Run `prove` with the same copy before the first key, then use Ctrl+T B and choose Turn on without opening.
Run `prove` again. Open only the link printed by the practice copy.
The practice copy passes this port to ccs. If another process owns it, choose a free port and recreate the copy. Without the flag the network stays disabled.

Use `up --agents` to add five Codex and five agy windows. Each has an idle, busy, long, question and finished example. Type a line in a practice agent window to finish a turn. These stand-ins only write transcripts. They do not run tools.
Claude windows also receive wrapped messages on private sockets. Check the parent window for notices.

### Practice scenarios

Use the same `--copy` throughout. Add these options to `up` as needed.

- `--heavy` adds 2,300 old conversations including a file over 200 MB. Use `--empty` separately for first use.
- `--offline` makes practice GitHub unreachable. `--refuse 30` refuses calls for 30 seconds instead. CCS may wait longer before retrying.
- `--accounts` adds two fake cswap slots, 1 and 2. `--away` starts with a twelve-hour absence and three outcomes.

While looking at the PR, run `python3 play.py --copy demo merged 'example/web#214'` to simulate another reviewer merging it.
Use `python3 play.py --copy demo crash` after a populated start to lose that copy's terminal server and start CCS again. Run `prove` again before accepting the reopen offer.
