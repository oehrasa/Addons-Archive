#!/usr/bin/env python3
"""Sync addon archive data to Zenodo.

One record per family bare repo (file: <family>.tar.gz), plus one meta
record (archive.db, missing.md, catalog.json). Families whose git refs
changed since last upload get a new version of their record.
"""
import hashlib
import json
import os
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
from datetime import date
from pathlib import Path

BASE = "https://zenodo.org/api"
TOKEN = os.environ["ZENODO_TOKEN"]
ROOT = Path(os.environ.get("DATA_ROOT", "data"))
FAMILIES = ROOT / "families"
STATE = ROOT / "zenodo-state.json"


# --- Zenodo API -----------------------------------------------------------

def api(method, path, json_body=None):
    last = None
    for attempt in range(3):
        try:
            return _api_once(method, path, json_body)
        except (urllib.error.HTTPError, urllib.error.URLError, TimeoutError) as e:
            if isinstance(e, urllib.error.HTTPError) and e.code < 500:
                raise
            last = e
            time.sleep(2 * (attempt + 1))
    raise last


def _api_once(method, path, json_body=None):
    headers = {"Authorization": f"Bearer {TOKEN}", "User-Agent": "addon/1.0"}
    data = None
    if json_body is not None:
        data = json.dumps(json_body).encode()
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(BASE + path, data=data, method=method, headers=headers)
    with urllib.request.urlopen(req) as r:
        body = r.read()
        return json.loads(body) if body else None


def upload_file(files_url, filename, path):
    """Upload a file to a deposition's files endpoint (multipart)."""
    for attempt in range(5):
        r = subprocess.run(
            ["curl", "-sS", "-f", "-X", "POST",
             "-H", f"Authorization: Bearer {TOKEN}",
             "-F", f"file=@{path}",
             "-F", f"name={filename}",
             files_url],
            capture_output=True)
        if r.returncode == 0:
            return
        time.sleep(5 * (2 ** attempt))
    raise RuntimeError(f"upload failed: {filename}")


def delete_file(bucket, filename):
    req = urllib.request.Request(f"{bucket}/{filename}", method="DELETE",
                                 headers={"Authorization": f"Bearer {TOKEN}"})
    with urllib.request.urlopen(req) as r:
        r.read()


def try_delete_file(bucket, filename):
    try:
        delete_file(bucket, filename)
    except Exception:
        pass


def create_deposition():
    return api("POST", "/deposit/depositions", json_body={})


def set_metadata(dep_id, metadata):
    api("PUT", f"/deposit/depositions/{dep_id}", json_body={"metadata": metadata})


def publish(dep_id):
    api("POST", f"/deposit/depositions/{dep_id}/actions/publish", json_body={})


def new_version(dep_id):
    try:
        resp = api("POST", f"/deposit/depositions/{dep_id}/actions/newversion", json_body={})
    except urllib.error.HTTPError as e:
        if e.code not in (400, 403):
            raise
        # draft may already exist; fetch latest draft
        dep = api("GET", f"/deposit/depositions/{dep_id}")
        draft_url = dep.get("links", {}).get("latest_draft")
        if not draft_url:
            raise
        req = urllib.request.Request(draft_url, headers={"Authorization": f"Bearer {TOKEN}", "User-Agent": "addon/1.0"})
        with urllib.request.urlopen(req) as r:
            return json.loads(r.read())
    # some responses give latest_draft link; prefer the full draft object
    draft_url = resp.get("links", {}).get("latest_draft")
    if draft_url and "files" not in resp.get("links", {}):
        req = urllib.request.Request(draft_url, headers={"Authorization": f"Bearer {TOKEN}", "User-Agent": "addon/1.0"})
        with urllib.request.urlopen(req) as r:
            return json.loads(r.read())
    return resp


# --- state ----------------------------------------------------------------

def load_state():
    if STATE.exists():
        return json.loads(STATE.read_text())
    return {"families": {}, "meta": None}


def save_state(state):
    STATE.write_text(json.dumps(state, indent=1))


def family_signature(d):
    out = subprocess.run(["git", "-C", str(d), "for-each-ref",
                          "--format=%(refname) %(objectname)"],
                         capture_output=True, text=True, check=True).stdout
    return hashlib.sha256(out.encode()).hexdigest()


def file_sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def load_family_names():
    db = sqlite3.connect(ROOT / "archive.db")
    rows = db.execute("SELECT family, name FROM repos WHERE family IS NOT NULL").fetchall()
    db.close()
    # DB stores family without ".git" suffix; dir names include it
    return { (fam if fam.endswith(".git") else f"{fam}.git"): name for fam, name in rows }


# --- upload helpers ------------------------------------------------------

def tar_family(d):
    fd, tmp = tempfile.mkstemp(suffix=".tar.gz")
    os.close(fd)
    subprocess.run(["tar", "-czf", tmp, "-C", str(FAMILIES), d.name], check=True)
    return Path(tmp)


def publish_family(family, title, sig):
    state = load_state()
    metadata = {
        "upload_type": "dataset",
        "title": title,
        "version": date.today().isoformat(),
        "access_right": "open",
        "creators": [{"name": "addon-archive"}],
        "description": f"Family bare repo for addon family {family}",
    }
    if family in state["families"]:
        dep = api("GET", f"/deposit/depositions/{state['families'][family]}")
        if dep.get("state") == "done":
            info = new_version(state["families"][family])
        else:
            info = dep  # resume unpublished draft
    else:
        info = create_deposition()
        state["families"][family] = info["id"]

    tmp = tar_family(FAMILIES / family)
    filename = f"{family}.tar.gz"
    try_delete_file(info["links"]["bucket"], filename)
    upload_file(info["links"]["files"], filename, tmp)
    tmp.unlink(missing_ok=True)

    set_metadata(info["id"], metadata)
    publish(info["id"])
    state["families"][family] = info["id"]
    state.setdefault("family_sigs", {})[family] = sig
    save_state(state)


def sync_meta():
    base = [ROOT / "archive.db", ROOT / "missing.md", ROOT / "catalog.json"]
    files = [p for p in base if p.exists()]
    if not files:
        return
    state = load_state()
    known = state.get("meta_files", {})
    if all(file_sha(p) == known.get(p.name) for p in files) and state.get("meta") is not None:
        return

    metadata = {
        "upload_type": "dataset",
        "title": "addon-archive-meta",
        "version": date.today().isoformat(),
        "access_right": "open",
        "creators": [{"name": "addon-archive"}],
        "description": "Archive database, missing report, catalog snapshot, and sync state.",
    }
    if state.get("meta") is None:
        info = create_deposition()
    else:
        dep = api("GET", f"/deposit/depositions/{state['meta']}")
        if dep.get("state") == "done":
            info = new_version(state["meta"])
        else:
            info = dep  # resume unpublished draft

    # include state in the record (write it with meta id so restore can find it)
    state["meta"] = info["id"]
    state["meta_files"] = {p.name: file_sha(p) for p in files}
    state["meta_files"][STATE.name] = "pending"
    save_state(state)
    state["meta_files"][STATE.name] = file_sha(STATE)
    save_state(state)
    files = files + [STATE]

    for p in files:
        try_delete_file(info["links"]["bucket"], p.name)
        upload_file(info["links"]["files"], p.name, p)

    set_metadata(info["id"], metadata)
    publish(info["id"])
    save_state(state)


def main():
    state = load_state()
    names = load_family_names()
    for d in sorted(FAMILIES.iterdir()):
        if not d.is_dir():
            continue
        sig = family_signature(d)
        if state.get("family_sigs", {}).get(d.name) == sig and d.name in state.get("families", {}):
            continue
        publish_family(d.name, names.get(d.name) or d.name, sig)
    sync_meta()


if __name__ == "__main__":
    main()
