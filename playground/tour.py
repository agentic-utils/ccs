"""Save four terminal tours and the practice page, one copy at a time."""
import argparse
import os
from pathlib import Path
import re
import socket
import subprocess
import sys


def practice_url(screen, port):
    match = re.search(rf"Web UI on, [^\n]*?(http://127\.0\.0\.1:{port}/p/[a-zA-Z0-9_-]+/)", screen)
    if not match:
        raise RuntimeError("The practice copy didn't show its link on the chosen port")
    return match.group(1)


def tour(copy, output, browser, binary):
    from playwright.sync_api import sync_playwright

    home = Path("/private/tmp/ccsplay" + copy)
    if not re.fullmatch("[a-zA-Z0-9_-]+", copy) or home.exists():
        sys.exit("Choose an unused practice copy name")
    output.mkdir(parents=True, exist_ok=False)

    def play(*args):
        return subprocess.check_output([sys.executable, Path(__file__).with_name("play.py"),
                                        "--copy", copy, *args], text=True)

    for cols, rows in ((190, 54), (80, 24)):
        for light in (False, True):
            label = f"{cols}x{rows}-" + ("light" if light else "dark")
            theme = ["--light"] if light else []
            with socket.socket() as probe:
                probe.bind(("127.0.0.1", 0))
                port = probe.getsockname()[1]
            args = ["--ccs", binary] if binary else []
            if cols == 190:
                args.extend(["--web-port", str(port)])
            print(label, flush=True)
            play("up", "--calm", "--cols", str(cols), "--rows", str(rows), *theme, *args)
            try:
                play("prove")
                for name, keys in (("sessions", []), ("prs", ["Tab"]), ("help", ["Tab", "?"])):
                    if keys:
                        play("keys", "-q", *keys)
                    play("look", output / f"{label}-{name}.png", *theme)
                if cols == 190:
                    screen = play("keys", "Escape", "C-t", "b", "2")
                    url = practice_url(screen, port)
                    play("prove")
                    with sync_playwright() as pw:
                        chrome = pw.chromium.launch(executable_path=str(browser))
                        try:
                            page = chrome.new_page(viewport={"width": 1520, "height": 900},
                                                   color_scheme="light" if light else "dark")
                            page.goto(url, wait_until="domcontentloaded")
                            page.wait_for_function("document.body.innerText.includes('orchestrator')")
                            page.screenshot(path=output / f"{label}-page.png")
                        finally:
                            chrome.close()
            finally:
                play("down")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--copy", required=True)
    parser.add_argument("--ccs")
    parser.add_argument("--browser", default=os.environ.get("CHROME") or next(iter(
        Path.home().glob("Library/Caches/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell")), None))
    parser.add_argument("output", type=Path)
    opts = parser.parse_args()
    if not opts.browser:
        parser.error("Set CHROME to a headless Chromium executable")
    tour(opts.copy, opts.output.resolve(), opts.browser, opts.ccs)
