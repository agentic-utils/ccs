# Use ccs in a browser

## Use it in a browser on this Mac

Press **Ctrl+T C**, select **Browser on this Mac**, press Enter and choose **Open in browser**. To start the listener without opening a tab, choose **Turn on without opening**. The page controls the same ccs as the terminal. Selecting a row, answering a question or changing a setting affects both.

### Sessions and needs-you

Click a session to select it or double-click to open its terminal tab. Click a closed group to expand it. **Ctrl+Y** opens needs-you. Pick a session and press Enter to answer its question or write to it. Tab and Shift+Tab move between sessions that need attention on the main screen, including from the message box.

In the message box, **Ctrl+K** cuts to the end, **Ctrl+U** to the start and **Ctrl+W** cuts the previous word. **Alt+Y** puts the last cut back in this browser tab. The **keys** panel also has buttons for these actions.

Click a question or permission prompt to give it the keyboard. Use the wheel over the prompt or an option preview to scroll it. On a review, scroll to the last answer before pressing Enter. Confirmations and rename prompts take the keyboard until you finish or cancel them.

When ccs runs a `!` command locally, Page Up and Page Down scroll its output. Press **Ctrl+S**, then `o` to send the output or `e` to send just the exit code. Esc cancels the choice.

Paste a screenshot into the message box or drop an image on the page. Short conversations sit above the box. Long conversations load from the end. Scroll up for more, press Shift+↑ for the oldest message or use Shift+↓ or **Jump to bottom** for the newest.

### Pull requests

**Ctrl+G** opens the PR list. Use the arrows to move, Enter to focus the pane and Tab to switch between conversation and diff. Click a tab to switch views. In the diff, use `{` and `}` for unresolved threads. Select text and use the browser’s copy command.

Actions use your GitHub account. Press `c` to comment or reply, `x` to request changes or `a` to approve. Enter on an approval opens a question. Press `y` to approve or `n` to return to the note. Esc drops the note. **Shift+R** resolves or reopens the selected thread immediately. **Ctrl+X** shows PR actions. Some actions, including closing a PR or changing draft status, take effect immediately. You can type a note or filter immediately. Wait for the box before posting a comment and for the confirmation before approving. If the selection or question changes before a key arrives, check the warning and retype the remaining keys.

### Layout and keys

Drag the divider or select **Settings → List width**, press Enter and use the arrows, then Enter. Double-click the divider or press `0` in resize mode to reset it. Sessions, PRs and needs-you share one saved adjustment from the default width. **Settings → Session list** hides the main list. Use **theme** for light, dark or system colours. **keys** shows the current shortcuts. Open it for separate buttons to move forwards and backwards, review a PR, or use shortcuts your browser takes over.

Opening or focusing a terminal tab still happens on the Mac. **Settings → Live session beside list** controls a real tmux pane, which stays in the terminal. The page cannot quit ccs. It reserves Ctrl+C for copying, so use the terminal for Ctrl+X Ctrl+C to interrupt a running turn.

### Access and shutdown

The listener runs inside ccs on 127.0.0.1. Keep its secret link private. Requests must match the host, and writes also require a same-origin request and a CSRF token. The setting and link survive an update restart. Choose **Settings → Browser on this Mac** then **Turn off** to stop serving the page. Restart it from the terminal.

## Use it from your phone

[Set up the phone page](remote.md) to read sessions and PRs away from your Mac. It runs separately from the terminal and starts read-only. Keep the local browser link private.

Use the wheel in help, the changelog, the away summary, usage, session tabs,
decisions, the bin and the merge plan. Click a usage period, a decision or
an away row. In Documents, click a title to open it. Click outside help,
the changelog, the away summary, usage or decisions to dismiss it.
Short notes time out while this page has focus.
