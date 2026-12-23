#!/usr/bin/env python3
"""Take the documentation's screenshots from a running demo, with headless
Chrome: light theme, at 2x, each in a rounded window outline on a transparent
ground, so that it sits well on a light and on a dark page.

  scripts/demo/run.sh &                      # the demo on 127.0.0.1:8787
  scripts/demo/shots.py http://127.0.0.1:8787 docs/screenshots

CHROME names the browser when it is not in its usual place. Every picture is
looked at before it is committed: the script only takes them.
"""
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

# name, page, width and height in CSS pixels (from 1040 wide the header is one row); a settings section scrolls itself to the top.
SHOTS = [
    ("home", "#/home", 1160, 722),
    ("library", "#/library", 1040, 780),
    ("plan", "#/plans/demo-plan-1", 1040, 780),
    ("history", "#/activity?t=history", 1040, 780),
    ("devices", "#/devices", 1040, 780),
    ("cleanup", "#/settings?a=s-cleanup", 1040, 780),
    ("connectors", "#/settings?a=s-connections", 1040, 1060),
    ("share", "#/settings?a=s-sharing", 1040, 780),
]
BLANK = 100_000  # bytes: a page with only its header is ~45 KB, the smallest drawn one over 200 KB
CHROMES = [os.environ.get("CHROME"), "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
           shutil.which("google-chrome"), shutil.which("chromium"), shutil.which("chrome")]


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    base, dest, only = sys.argv[1].rstrip("/"), pathlib.Path(sys.argv[2]), sys.argv[3:]
    chrome = next((c for c in CHROMES if c and os.path.exists(c)), None)
    if not chrome:
        sys.exit("shots: no Chrome found; set CHROME")
    dest.mkdir(parents=True, exist_ok=True)
    taken = []
    with tempfile.TemporaryDirectory() as tmp:
        for name, page, width, height in SHOTS:
            if only and name not in only:
                continue
            # Framed, so that a page that scrolls to a section is drawn scrolled.
            frame = pathlib.Path(tmp) / f"{name}.html"
            frame.write_text(f'<body style="margin:0"><iframe src="{base}/{page}" '
                             f'style="box-sizing:border-box;width:{width}px;height:{height}px;'
                             f'border:1px solid #B9B0A0;border-radius:12px;display:block"></iframe>')
            out = (dest / f"{name}.png").resolve()
            shot = pathlib.Path(tmp) / f"{name}.png"
            for _ in range(3):  # a page may be shot before it has drawn
                shot.unlink(missing_ok=True)
                subprocess.run([chrome, "--headless=new", "--hide-scrollbars", f"--user-data-dir={tmp}/profile",
                                "--blink-settings=preferredColorScheme=1", "--force-device-scale-factor=2", "--default-background-color=00000000",
                                "--virtual-time-budget=20000", f"--window-size={width},{height}",
                                f"--screenshot={shot}", frame.as_uri()], capture_output=True, timeout=120)
                if shot.exists() and shot.stat().st_size > BLANK:
                    break
            else:
                sys.exit(f"shots: {name} was not taken, or came out blank three times")
            # A frame that did not scroll to its section repeats another picture.
            if shot.read_bytes() in taken:
                sys.exit(f"shots: {name} repeats an earlier picture; take it in a browser window at 2x")
            taken.append(shot.read_bytes())
            shutil.copyfile(shot, out)
            print(f"shots: {out}")


main()
