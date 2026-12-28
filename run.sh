#!/usr/bin/env bash
# Daily job: archive, then back up, then tell Healthchecks how it went.
cd "$(dirname "$0")" || exit 1
. ./.env

# reason: one instance only, so a slow run can't overlap the next
exec 9>lock
flock -n 9 || exit 0

# reason: sync runs only after a successful archive, never from a half-run
python3 -u archive.py data && rclone sync data "$B2_DEST"
status=$?

# reason: /0 means success, anything else alerts; no ping at all alerts too
curl -fsS -m 30 --retry 3 -o /dev/null "$HC_URL/$status"
exit $status
