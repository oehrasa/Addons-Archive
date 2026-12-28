#!/usr/bin/env python3
"""Restore full archive state from Zenodo (for cron/bootstrap).

Downloads meta record (archive.db, zenodo-state.json, missing.md, catalog.json)
and all family tarballs referenced by the state, extracting them under DATA_ROOT.
"""
import json
import os
import subprocess
import tarfile
import sys
import tempfile
import urllib.parse
import urllib.request
from pathlib import Path

BASE = "https://zenodo.org/api"
ROOT = Path(os.environ.get("DATA_ROOT", "data"))


def fetch_json(url):
    req = urllib.request.Request(url, headers={"User-Agent": "addon-archive/1.0"})
    with urllib.request.urlopen(req, timeout=60) as r:
        return json.load(r)


def download(url, dest):
    req = urllib.request.Request(url, headers={"User-Agent": "addon-archive/1.0"})
    with urllib.request.urlopen(req, timeout=120) as r:
        dest.write_bytes(r.read())


def safe_extract(tar_path, dest):
    dest = Path(dest).resolve()
    with tarfile.open(tar_path) as tf:
        for m in tf.getmembers():
            target = (dest / m.name).resolve()
            if not str(target).startswith(str(dest) + os.sep) and target != dest:
                raise SystemExit(f"unsafe path in tar: {m.name}")
        tf.extractall(dest)


def find_record(title):
    q = urllib.parse.quote(f'title:"{title}"')
    data = fetch_json(f"{BASE}/records?q={q}&size=1&sort=mostrecent")
    hits = data.get("hits", {}).get("hits", [])
    return hits[0] if hits else None


def record_files(record):
    return {f["key"]: f["links"]["self"] for f in record.get("files", [])}


def main():
    ROOT.mkdir(parents=True, exist_ok=True)
    (ROOT / "families").mkdir(parents=True, exist_ok=True)

    meta = find_record("addon-archive-meta")
    if not meta:
        print("no meta record found; starting fresh")
        return

    files = record_files(meta)
    for name in ("archive.db", "zenodo-state.json", "missing.md", "catalog.json"):
        if name in files:
            download(files[name], ROOT / name)
            print(f"restored {name}")

    state_path = ROOT / "zenodo-state.json"
    if not state_path.exists():
        print("no state file; nothing to restore")
        return
    state = json.loads(state_path.read_text())

    for family, rec_id in (state.get("families") or {}).items():
        target = ROOT / "families" / family
        if target.exists():
            continue
        rec = fetch_json(f"{BASE}/records/{rec_id}")
        files = record_files(rec)
        tar_name = f"{family}.tar.gz"
        # accept either <family>.tar.gz or <family> (legacy)
        url = files.get(tar_name) or files.get(family)
        if not url:
            print(f"skip {family}: no tarball in record")
            continue
        with tempfile.NamedTemporaryFile(suffix=".tar.gz") as tmp:
            download(url, Path(tmp.name))
            safe_extract(tmp.name, ROOT / "families")
        print(f"restored {family}")


if __name__ == "__main__":
    main()
