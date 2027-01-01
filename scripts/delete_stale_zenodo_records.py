#!/usr/bin/env python3
"""Delete stale Zenodo records via the record deletion-request API.

Zenodo allows record owners to delete published records within 30 days of
publication (via the web UI "Manage" -> "Delete record"). The underlying API
call is:

    POST https://zenodo.org/api/records/<id>/request-deletion
    {"reason": "<removal reason id>"}

With an immediate-deletion policy (within the 30-day grace period) the request
is auto-accepted and the record becomes a tombstone (HTTP 200).

Requires ZENODO_TOKEN (personal access token with deposit:write +
deposit:actions for the account that owns the records).

Usage:
    ZENODO_TOKEN=... python3 scripts/delete_stale_zenodo_records.py \
        scripts/stale_zenodo_records.json

    # inspect what would be deleted
    python3 scripts/delete_stale_zenodo_records.py \
        scripts/stale_zenodo_records.json --dry-run

    # pick another removal reason
    ... --reason copyright
"""

import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request

BASE = os.environ.get("ZENODO_BASE", "https://zenodo.org/api").rstrip("/")
REMOVAL_REASONS = ("copyright", "duplicate", "personal-data", "retracted", "test-record")


def load_ids(path):
    data = json.load(open(path))
    if isinstance(data, dict) and isinstance(data.get("records"), list):
        raw = [r["id"] if isinstance(r, dict) else r for r in data["records"]]
    elif isinstance(data, dict):
        raw = list(data.values())
    elif isinstance(data, list):
        raw = data
    else:
        raise ValueError("unsupported record list format")
    ids = []
    seen = set()
    for v in raw:
        rid = int(v)
        if rid not in seen:
            seen.add(rid)
            ids.append(rid)
    return ids


def api_request(method, url, token=None, payload=None, tries=8):
    last = None
    for attempt in range(tries):
        body = json.dumps(payload).encode() if payload is not None else None
        req = urllib.request.Request(url, data=body, method=method)
        req.add_header("User-Agent", "addon-archive/1.0")
        req.add_header("Accept", "application/json")
        if body is not None:
            req.add_header("Content-Type", "application/json")
        if token:
            req.add_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                raw = r.read()
            return r.status, raw
        except urllib.error.HTTPError as e:
            raw = e.read()
            if e.code == 429 or e.code >= 500:
                last = (e.code, raw)
                retry_after = e.headers.get("Retry-After")
                wait = int(retry_after) if retry_after and retry_after.isdigit() else min(15 * (attempt + 1), 90)
                time.sleep(wait)
                continue
            return e.code, raw
        except Exception as e:  # network errors
            last = (0, str(e).encode())
            time.sleep(min(10 * (attempt + 1), 60))
    return last


def delete_record(rid, token, reason, delay, dry_run):
    url = f"{BASE}/records/{rid}/request-deletion"
    if dry_run:
        print(f"[dry-run] POST {url} reason={reason}")
        return "dry"
    # Skip records that are already deleted (410 tombstone).
    get_status, _ = api_request("GET", f"{BASE}/records/{rid}", token=token)
    if get_status == 410:
        print(f"[already-deleted] {rid}")
        return "already_deleted"
    status, raw = api_request("POST", url, token=token, payload={"reason": reason})
    text = raw.decode("utf-8", "replace").strip()
    if status == 200:
        print(f"[deleted] {rid}")
        return "deleted"
    if status == 201:
        print(f"[submitted-not-deleted] {rid}: {text[:200]}")
        return "submitted"
    if status in (400, 409) and "deletion status" in text.lower():
        print(f"[already-deleted] {rid}: {text[:200]}")
        return "already_deleted"
    print(f"[failed] {rid}: http {status}: {text[:300]}")
    return "failed"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("records", help="JSON file with record ids (stale_zenodo_records.json)")
    ap.add_argument("--reason", default="retracted", choices=REMOVAL_REASONS)
    ap.add_argument("--delay", type=float, default=1.5, help="seconds between requests")
    ap.add_argument("--limit", type=int, default=0, help="only process the first N records")
    ap.add_argument("--dry-run", action="store_true")
    args = ap.parse_args()

    token = os.environ.get("ZENODO_TOKEN", "")
    if not token and not args.dry_run:
        print("ZENODO_TOKEN is required", file=sys.stderr)
        return 2
    ids = load_ids(args.records)
    if args.limit > 0:
        ids = ids[: args.limit]
    print(f"records: {len(ids)} reason: {args.reason} dry_run: {args.dry_run}", flush=True)

    counts = {"deleted": 0, "already_deleted": 0, "submitted": 0, "failed": 0, "dry": 0}
    for i, rid in enumerate(ids, 1):
        result = delete_record(rid, token, args.reason, args.delay, args.dry_run)
        counts[result] += 1
        print(f"progress {i}/{len(ids)}: {result}={counts[result]}", flush=True)
        if not args.dry_run and i < len(ids):
            time.sleep(args.delay)
    print("summary:", json.dumps(counts), flush=True)
    if counts["failed"] or counts["submitted"]:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
