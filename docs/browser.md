# Use ccs in a browser

## Use it in a browser on this Mac

`Ctrl+T B` turns on the web UI: this ccs in a browser tab, with a desktop layout (the list on the left, the conversation and its message box on the right, popups on top). It isn't a second app: the page draws what the ccs in your terminal draws, and every key you press on the page goes to that ccs as if typed there, so every key, chord and popup works the same, except anything that would quit ccs (Ctrl+C, or Enter with nothing listed). The page doesn't draw the needs-you screen (`Ctrl+T Y`): while it's open in the terminal the page says so, and Esc closes it. Click a session to select it, double-click to open it, click a `N closed` line to open it, and paste a screenshot into the message box or drop an image file anywhere on the page. The `theme` button switches between dark, light and your system's setting. The `keys` button lists every key that works right now; click one to press it. Tab and Shift+Tab always go to ccs (the next or previous session that needs you), wherever you last clicked. A long conversation loads its latest part first and the rest as you scroll up; scrolled back, a Jump to bottom bar shows, and Shift+↓ or a click on it goes to the newest message, Shift+↑ to the oldest. Actions that open or focus a terminal tab still do so on the Mac.

`Ctrl+T B` opens a small menu: **Open in browser** (turning it on first if it's off), **Turn on without opening** while it's off, and **Turn off** while it's on; Esc leaves it as it is. It runs inside ccs, so it's up while ccs is: turned on, it starts with every ccs (the header says `^T B web: on`) and survives an update's restart at the same address. The page's `keys` panel offers `^T B` too, and its menu works there as in the terminal; Turn off from the page stops serving that page as well, so the page says the web UI was turned off and stops reconnecting, and `Ctrl+T B` in the terminal turns it on again. It listens on `127.0.0.1` only, under a secret link ccs opens for you, and checks every request as `ccs serve --preview` does ([docs/remote.md](remote.md#the-web-ui-on-this-mac-t-b)).

## Use it from your phone

`ccs serve` shows your sessions, their questions, transcripts and PRs as a web page, and with `--allow-write` sends messages and launches, closes or restarts sessions. With `ccs hook install` (Claude Code's PermissionRequest hook), prompts and questions wait on the page to be answered by their id while `ccs serve --allow-write` runs, and go back to their tab when you press a key on the Mac. The ccs list answers a held prompt too, in its bottom pane. It listens on loopback only, behind a Cloudflare Tunnel with Cloudflare Access, and checks Access's signed token on every request itself:

```bash
ccs serve --host ccs.example.com --team <team> --aud <AUD tag> --email you@example.com [--allow-write]
```

`ccs serve --preview [--allow-write]` shows the same pages on this Mac, with no Access, under a secret link it prints and opens (`http://127.0.0.1:7467/p/<secret>/`), to try them first. Each write shows what it will do and asks you to confirm first, and every request is logged to the activity log. Setup and the security model: [docs/remote.md](remote.md).
