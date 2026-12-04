#!/usr/bin/env bash
# B1 - restore the Line 13 pipeline state at the start of an Actions cycle.
#
# Transfer tool: the AWS CLI against Cloudflare R2's S3-compatible API.
# Why aws CLI and not rclone: aws CLI v2 is preinstalled on GitHub's
# ubuntu-latest runner images; rclone is not, and every extra install
# step is a failure mode inside a time-boxed cycle. R2 speaks S3, so
# the preinstalled tool is sufficient.
#
# Behaviour:
#   - Downloads s3://$R2_BUCKET/line13/state/hire-state.dump (+ .sha256)
#   - Verifies the checksum. A corrupt artifact is a FAILED run, not a
#     cold run: silently cold-running on corruption would hide exactly
#     the failure B1 exists to prevent.
#   - No artifact at all (first ever cycle, or bucket emptied by hand)
#     is the designed cold run: exits 0 and reports STATE_RESTORED=false.
#   - Restores into the compose db service, which must already be up.
#     The restore uses pg_restore --clean --if-exists because the
#     target is NEVER truly empty in Actions: the compose db service
#     mounts migrations/ as docker-entrypoint-initdb.d, so a fresh
#     volume already carries the full schema before this script runs.
#     --clean drops the dumped objects first and rebuilds the state
#     exactly as dumped; the migrate step that follows then applies
#     anything newer than the dump.
#
# Result is written to state/restore-result.env (KEY=VALUE lines) in
# the current directory for the workflow to source.
#
# Required env: R2_BUCKET, R2_ENDPOINT, AWS_ACCESS_KEY_ID,
# AWS_SECRET_ACCESS_KEY (the workflow maps the R2 token secrets onto
# the AWS names). AWS_DEFAULT_REGION defaults to "auto" (R2's value).

set -euo pipefail

: "${R2_BUCKET:?R2_BUCKET is required}"
: "${R2_ENDPOINT:?R2_ENDPOINT is required (https://<account-id>.r2.cloudflarestorage.com)}"
export AWS_DEFAULT_REGION="${AWS_DEFAULT_REGION:-auto}"
export AWS_PAGER=""

KEY="line13/state/hire-state.dump"
WORKDIR="${STATE_WORKDIR:-state}"
mkdir -p "$WORKDIR"
RESULT="$WORKDIR/restore-result.env"

s3() { aws s3 --endpoint-url "$R2_ENDPOINT" "$@"; }

echo "STATE_RESTORED=false" > "$RESULT"

if ! s3api_head=$(aws s3api --endpoint-url "$R2_ENDPOINT" head-object \
      --bucket "$R2_BUCKET" --key "$KEY" 2>/dev/null); then
  echo "restore-state: no state artifact at s3://$R2_BUCKET/$KEY - cold run"
  echo "STATE_COLD_RUN=true" >> "$RESULT"
  exit 0
fi
echo "restore-state: artifact present: $s3api_head" | head -c 300; echo

s3 cp "s3://$R2_BUCKET/$KEY" "$WORKDIR/hire-state.dump"
s3 cp "s3://$R2_BUCKET/$KEY.sha256" "$WORKDIR/hire-state.dump.sha256"

( cd "$WORKDIR" && sha256sum -c hire-state.dump.sha256 )

# Wait for the REAL server, not the entrypoint's temporary init server:
# pg_isready alone passes against the temp server, which the entrypoint
# then stops to run the initdb scripts (our migrations) and restart -
# a pg_restore fired in that gap dies on a missing socket (cycle run 4,
# 2026-12-04). A real query, required to succeed twice 5s apart, only
# passes once the final server is up and stable.
wait_for_db() {
  local ok=0
  for _ in $(seq 1 60); do
    if docker compose exec -T db psql -U hire -d hire -tAc "SELECT 1" >/dev/null 2>&1; then
      ok=$((ok + 1))
      [ "$ok" -ge 2 ] && return 0
    else
      ok=0
    fi
    sleep 5
  done
  echo "restore-state: database never became query-ready" >&2
  return 1
}

wait_for_db

# Retry the restore itself on a connection failure - belt and braces
# against any residual restart window.
attempt=0
until docker compose exec -T db pg_restore -U hire -d hire --no-owner --exit-on-error \
  --clean --if-exists \
  < "$WORKDIR/hire-state.dump"; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 3 ]; then
    echo "restore-state: pg_restore failed after $attempt attempts" >&2
    exit 1
  fi
  echo "restore-state: pg_restore attempt $attempt failed - waiting for db and retrying"
  wait_for_db
done

jobs=$(docker compose exec -T db psql -U hire -d hire -tAc "SELECT count(*) FROM jobs" || echo "?")
boards=$(docker compose exec -T db psql -U hire -d hire -tAc "SELECT count(*) FROM boards" || echo "?")
echo "restore-state: restored. jobs=$jobs boards=$boards"
{
  echo "STATE_RESTORED=true"
  echo "STATE_COLD_RUN=false"
  echo "STATE_JOBS=$jobs"
  echo "STATE_BOARDS=$boards"
} > "$RESULT"
