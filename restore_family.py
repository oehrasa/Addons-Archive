#!/usr/bin/env python3
"""Restore one family bare repo from its Zenodo tarball.

Usage: restore_family.py <family>

Finds the Zenodo record whose title matches the repo full name for this
family, downloads the file <family>.tar.gz, and extracts it into
data/families/ (recreating families/<family>.git).
"""
import json
import os
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import urllib.parse
import urllib.request
from pathlib import Path

BASE = "https://zenodo.org/api"
ROOT = Path(os.environ.get("DATA_ROOT", "data"))


def load_title_for_family(family):
    db = sqlite3.connect(ROOT / "archive.db")
    row = db.execute("SELECT name FROM repos WHERE family=?", (family,)).fetchone()
    db.close()
    return row[0] if row else family


def find_record(title):
    q = urllib.parse.quote(f'title:"{title}"')
    url = f"{BASE}/records?q={q}&size=1"
    with urllib.request.urlopen(url) as r:
        data = json.load(r)
    hits = data["hits"]["hits"]
    if not hits:
        raise SystemExit(f"no Zenodo record found for title {title!r}")
    return hits[0]


def download_file(record, filename):
    for f in record["files"]:
        if f["key"] == filename:
            with urllib.request.urlopen(f["links"]["self"]) as r:
                return r.read()
    raise SystemExit(f"file {filename!r} not found in record {record['metadata']['title']!r}")


def safe_extract(tar_path, dest):
    dest = Path(dest).resolve()
    with tarfile.open(tar_path) as tf:
        for m in tf.getmembers():
            target = (dest / m.name).resolve()
            if not str(target).startswith(str(dest) + os.sep) and target != dest:
                raise SystemExit(f"unsafe path in tar: {m.name}")
        tf.extractall(dest)


def main():
    if not (ROOT / "archive.db").exists():
        raise SystemExit(f"no archive.db under {ROOT}; run the archive first")
    family = sys.argv[1]
    if "/" in family or "\\" in family or family in (".", ".."):
        raise SystemExit("invalid family name")
    title = load_title_for_family(family)
    record = find_record(title)
    data = download_file(record, f"{family}.tar.gz")
    (ROOT / "families").mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(suffix=".tar.gz") as tmp:
        tmp.write(data)
        tmp.flush()
        safe_extract(tmp.name, ROOT / "families")


if __name__ == "__main__":
    main()
