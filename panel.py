#!/usr/bin/env python3
"""Control panel for the addon archive. Listens on 127.0.0.1 only."""
import sqlite3, subprocess, sys
import urllib.parse
from datetime import datetime, timedelta, timezone
from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from archive import MISSING_AFTER

PORT = 8787
STYLE = ("body{font:16px system-ui;max-width:60rem;margin:auto;padding:1rem;color-scheme:light dark}"
         "table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid #8886;"
         "padding:.4rem;text-align:left;overflow-wrap:anywhere}")


def table(headings, rows):
    if not rows:
        return "<p>None.</p>"
    def row(cells, tag):
        return "<tr>" + "".join(f"<{tag}>{escape(str(c or '-'))}</{tag}>" for c in cells) + "</tr>"
    return "<table>" + row(headings, "th") + "".join(row(r, "td") for r in rows) + "</table>"


def render(root):
    db = sqlite3.connect(Path(root) / "archive.db")
    try:
        run = db.execute("SELECT finished, git_failures FROM last_run").fetchone()
        total = db.execute("SELECT COUNT(*) FROM repos").fetchone()[0]
        missing = db.execute("SELECT name, reason, last_ok, family, id FROM repos "
                             "WHERE fails>=? ORDER BY name", (MISSING_AFTER,)).fetchall()
        families = db.execute("SELECT family, name FROM repos "
                              "WHERE family IS NOT NULL ORDER BY family").fetchall()
    except sqlite3.OperationalError:  # tables don't exist before the first run
        run, total, missing, families = None, 0, [], []
    finally:
        db.close()

    status, failures = "No run yet", []
    if run:
        finished = datetime.fromisoformat(run[0])
        status = f"Last finished run: {finished:%Y-%m-%d %H:%M} UTC"
        if datetime.now(timezone.utc) - finished > timedelta(hours=36):
            status += " (overdue: check archive.log)"
        failures = [[n] for n in run[1].splitlines()]

    parts = [f"<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width'>"
             f"<title>Addon archive</title><style>{STYLE}</style><h1>Addon archive</h1>"
             f"<p>{status}. {total} repos tracked.</p>"
             "<form method=post action=/run><button>Run now</button></form>"
             f"<h2>Missing ({len(missing)})</h2>"]
    parts.append(table(["Repo", "Reason", "Last saved", "Family", "ID"], missing))
    parts.append(f"<h2>Git failures, last run ({len(failures)})</h2>")
    parts.append(table(["Repo"], failures))
    parts.append(f"<h2>Families ({len(families)})</h2>")
    parts.append(table(["Family", "Repo"], families))
    for f, _ in families:
        parts.append(f'<form method=post action=/restore><input name=family value="{escape(f)}">'
                      f'<button>Restore {escape(f)}</button></form>')
    parts.append("<p>Restore downloads the family's tarball from Zenodo.</p>")
    return "".join(parts)


def make_server(root, port, start):
    class Handler(BaseHTTPRequestHandler):
        def local(self):
            # reason: a foreign Host means DNS rebinding, another website posing as this one
            return self.headers.get("Host", "").split(":")[0] in ("127.0.0.1", "localhost")

        def do_GET(self):
            if not self.local() or self.path != "/":
                return self.send_error(403 if not self.local() else 404)
            body = render(root).encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self):
            # reason: Origin must match, so other pages can't press the button for you
            same = self.headers.get("Origin") == f"http://{self.headers.get('Host')}"
            if not (self.local() and same and self.path in ("/run", "/restore")):
                return self.send_error(403)
            if self.path == "/run":
                start()
            else:
                length = int(self.headers.get("Content-Length", 0) or 0)
                form = urllib.parse.parse_qs(self.rfile.read(length).decode())
                family = form.get("family", [None])[0]
                if family:
                    start_restore(family)
            self.send_response(303)
            self.send_header("Location", "/")
            self.end_headers()

        def log_message(self, *args):
            pass

    # reason: loopback only; reach it through an SSH tunnel, never an open port
    return ThreadingHTTPServer(("127.0.0.1", port), Handler)


def start_run():
    here = Path(__file__).resolve().parent
    with open(here / "archive.log", "a") as log:
        # run.sh holds the lock, so pressing twice can't start two runs
        subprocess.Popen([str(here / "run.sh")], stdout=log, stderr=log)


def start_restore(family):
    if not family or "/" in family or "\\" in family or family in (".", ".."):
        return
    here = Path(__file__).resolve().parent
    with open(here / "archive.log", "a") as log:
        subprocess.Popen([sys.executable, str(here / "restore_family.py"), family],
                         stdout=log, stderr=log)


if __name__ == "__main__":
    make_server(sys.argv[1], PORT, start_run).serve_forever()
