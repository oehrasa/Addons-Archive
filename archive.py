#!/usr/bin/env python3
"""Archive Meteor addon repositories. Needs Python 3.9+, git, and GITHUB_TOKEN."""
import argparse, json, os, shutil, sqlite3, subprocess, tempfile, time, urllib.error, urllib.parse, urllib.request
from datetime import date, datetime, timezone
from pathlib import Path

CATALOG = "https://raw.githubusercontent.com/cqb13/meteor-addon-scanner/refs/heads/addons/addons.json"
TOKEN = os.environ.get("GITHUB_TOKEN")
MISSING_AFTER = 3  # failed days (no success in between) before a repo is reported
REUSED = "name reused by a different repo"
FORK_AHEAD_MIN = 2  # skip forks with fewer unique commits than this vs parent

SCHEMA = """
CREATE TABLE IF NOT EXISTS repos(
  id INTEGER PRIMARY KEY, name TEXT, family TEXT, first_seen TEXT, last_ok TEXT,
  last_fail TEXT, fails INTEGER DEFAULT 0, reason TEXT);
CREATE TABLE IF NOT EXISTS roots(root TEXT PRIMARY KEY, family TEXT);
CREATE TABLE IF NOT EXISTS last_run(finished TEXT, git_failures TEXT);
"""


def git(*args, stdin=None):
    env = {**os.environ, "GIT_TERMINAL_PROMPT": "0"}  # a private repo must fail, not prompt
    return subprocess.run(["git", *args], input=stdin, env=env, check=True,
                          capture_output=True, text=True, timeout=1800).stdout


def _gh_get(url):
    headers = {"User-Agent": "addon-archive"}
    if TOKEN:
        headers["Authorization"] = f"Bearer {TOKEN}"
    req = urllib.request.Request(url, headers=headers)
    while True:
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                return json.load(r), None
        except urllib.error.HTTPError as e:
            if e.code == 401:
                raise SystemExit("GITHUB_TOKEN rejected")
            if e.code in (403, 429):
                if e.headers.get("x-ratelimit-remaining") == "0":
                    wait = int(e.headers.get("x-ratelimit-reset", "0")) - time.time() + 5
                    print(f"rate limited, sleeping {wait:.0f}s", flush=True)
                    time.sleep(max(wait, 5))
                    continue
                if "access blocked" in e.read().decode(errors="replace").lower():
                    return None, "access blocked by GitHub"
                return None, None
            reason = {404: "deleted or private", 451: "legal takedown"}.get(e.code)
            return None, reason
        except (OSError, ValueError):
            return None, None


def lookup(name):
    """Return (repo_json, None), (None, reason) if gone, or (None, None) if unknown."""
    return _gh_get(f"https://api.github.com/repos/{name}")


def fork_has_unique_commits(info, min_ahead=2):
    """Return True if fork has >= min_ahead commits not in parent (Compare API)."""
    parent = info.get("parent") or {}
    parent_full = parent.get("full_name")
    if not parent_full:
        return True  # no parent info; be conservative and keep
    base = urllib.parse.quote(parent.get("default_branch") or "master", safe="")
    owner = (info.get("full_name", "/").split("/")[0])
    ref = urllib.parse.quote(info.get("default_branch") or "master", safe="")
    head = urllib.parse.quote(f"{owner}:{info.get('default_branch') or 'master'}", safe=":")
    url = f"https://api.github.com/repos/{parent_full}/compare/{base}...{head}"
    data, err = _gh_get(url)
    if data is None:
        # compare failed (unknown) - keep the fork rather than drop silently
        return True
    ahead = data.get("ahead_by", 0)
    return ahead >= min_ahead


def pin(repo_dir, rid):
    """Keep every tip ever fetched reachable, so force-pushes and gc can't drop it."""
    shas = git("-C", repo_dir, "for-each-ref", "--format=%(objectname)", f"refs/live/{rid}").split()
    cmds = "".join(f"update refs/keep/{s} {s}\n" for s in set(shas))
    if cmds:
        git("-C", repo_dir, "update-ref", "--stdin", stdin=cmds)


def fetch(repo_dir, source, rid):
    pin(repo_dir, rid)  # covers a previous run that died between fetch and pin
    # --prune avoids branch-name clashes; it is safe because tips are already pinned
    git("-C", repo_dir, "fetch", "--quiet", "--prune", "--no-tags", source,
        f"+refs/heads/*:refs/live/{rid}/heads/*", f"+refs/tags/*:refs/live/{rid}/tags/*")
    pin(repo_dir, rid)


def add_new(db, families, url, rid):
    """Clone once, pick the family by root commit, store it there."""
    with tempfile.TemporaryDirectory(dir=families.parent) as tmp:
        git("clone", "--quiet", "--bare", url, tmp)  # --bare skips pull request refs
        roots = sorted(git("-C", tmp, "rev-list", "--max-parents=0", "--all").split())
        if not roots:
            return None  # empty repo: try again next run
        found = [r[0] for x in roots
                 for r in db.execute("SELECT family FROM roots WHERE root=?", (x,))]
        family = found[0] if found else roots[0]
        repo_dir = families / f"{family}.git"
        if not repo_dir.exists():
            git("init", "--quiet", "--bare", str(repo_dir))
        fetch(str(repo_dir), tmp, rid)
    db.executemany("INSERT OR IGNORE INTO roots VALUES(?,?)", [(x, family) for x in roots])
    return family


def mark_reused(db, rid):
    # definitive, so report at once; the row's name now belongs to someone else
    db.execute("UPDATE repos SET fails=?, reason=? WHERE id=?", (MISSING_AFTER, REUSED, rid))


def fail(db, rid, reason):
    today = date.today().isoformat()  # count once per day, however often we run
    db.execute("UPDATE repos SET fails=fails+1, last_fail=?, reason=? "
               "WHERE id=? AND last_fail IS NOT ?", (today, reason, rid, today))


def report(db, path):
    rows = db.execute("SELECT name, reason, last_ok, family, id FROM repos "
                      "WHERE fails>=? ORDER BY name", (MISSING_AFTER,)).fetchall()
    lines = ["# Missing repositories", "",
             "| Repo | Reason | Last seen | Family | ID |", "|---|---|---|---|---|"]
    lines += [f"| {n} | {why} | {ok or 'never'} | {(f or '-')[:12]} | {i} |"
              for n, why, ok, f, i in rows]
    path.write_text("\n".join(lines) + "\n")


def save_run(db, git_failures):
    """One row describing the latest finished run, for the panel."""
    db.execute("DELETE FROM last_run")
    db.execute("INSERT INTO last_run VALUES(?,?)",
               (datetime.now(timezone.utc).isoformat(), "\n".join(git_failures)))
    db.commit()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("root", type=Path, help="archive directory")
    ap.add_argument("--limit", type=int, help="only the first N catalog entries (testing)")
    args = ap.parse_args()
    if not TOKEN and not args.limit:
        raise SystemExit("Set GITHUB_TOKEN (without it GitHub allows 60 requests per hour)")

    families = args.root.resolve() / "families"
    families.mkdir(parents=True, exist_ok=True)
    db = sqlite3.connect(args.root / "archive.db")
    db.executescript(SCHEMA)

    with urllib.request.urlopen(CATALOG, timeout=60) as r:
        catalog = [a["repo"]["id"] for a in json.load(r)][: args.limit]
    known = dict(db.execute("SELECT name, id FROM repos WHERE reason IS NOT ?", (REUSED,)))
    names = dict.fromkeys([*known, *catalog])  # union: delisted repos stay checked
    done = set()
    git_failures = []

    for name in names:
        info, gone = lookup(name)
        old = known.get(name)
        if info is None:
            if gone and old and old not in done:
                fail(db, old, gone)
                db.commit()
            elif not old:
                print(f"skip {name}: {gone or 'lookup failed'}")
            continue
        # skip forks with fewer than FORK_AHEAD_MIN unique commits vs parent
        if info.get("fork") and not fork_has_unique_commits(info, FORK_AHEAD_MIN):
            print(f"skip fork (no unique commits): {info.get('full_name', name)}")
            continue
        rid, full = info["id"], info["full_name"]
        if old and old != rid:
            mark_reused(db, old)
        if rid in done:
            continue
        done.add(rid)
        db.execute("INSERT OR IGNORE INTO repos(id, name, first_seen) VALUES(?,?,?)",
                   (rid, full, date.today().isoformat()))
        db.execute("UPDATE repos SET name=?, fails=0, last_fail=NULL, reason=NULL WHERE id=?",
                   (full, rid))
        family = db.execute("SELECT family FROM repos WHERE id=?", (rid,)).fetchone()[0]
        url = info["clone_url"]
        try:
            if family:
                fetch(str(families / f"{family}.git"), url, rid)
            else:
                family = add_new(db, families, url, rid)
            if family:
                db.execute("UPDATE repos SET family=?, last_ok=? WHERE id=?",
                           (family, date.today().isoformat(), rid))
                print(f"ok {full}")
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as e:
            git_failures.append(full)
            print(f"git failed {full}: {(e.stderr or str(e))[-300:]}")
        db.commit()  # per repo, so an interrupted run resumes cleanly

    db.commit()
    report(db, args.root / "missing.md")
    save_run(db, git_failures)


if __name__ == "__main__":
    main()
