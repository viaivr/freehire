#!/usr/bin/env bash
# B1 - save the Line 13 pipeline state at the end of an Actions cycle.
#
# Dumps the whole hire database (pg_dump custom format - compressed,
# single artifact, selective restore) from the compose db service,
# checksums it, rotates the previous artifact inside the bucket, and
# uploads dump + checksum + a small meta JSON to Cloudflare R2 via the
# AWS CLI (see restore-state.sh for why aws CLI).
#
# Runs under the workflow's if: always() discipline AFTER the exporter:
# a degraded cycle still saves the state it proved, so the next cycle
# resumes from real board health instead of cold (code strip section 4).
# A dump failure must fail the step loudly - state loss disguised as
# success is the one silent failure this design refuses.
#
# Required env: R2_BUCKET, R2_ENDPOINT, AWS_ACCESS_KEY_ID,
# AWS_SECRET_ACCESS_KEY. Optional: GITHUB_RUN_ID / GITHUB_SHA are read
# for the meta file when present.

set -euo pipefail

: "${R2_BUCKET:?R2_BUCKET is required}"
: "${R2_ENDPOINT:?R2_ENDPOINT is required (https://<account-id>.r2.cloudflarestorage.com)}"
export AWS_DEFAULT_REGION="${AWS_DEFAULT_REGION:-auto}"
export AWS_PAGER=""

KEY="line13/state/hire-state.dump"
WORKDIR="${STATE_WORKDIR:-state}"
mkdir -p "$WORKDIR"

s3() { aws s3 --endpoint-url "$R2_ENDPOINT" "$@"; }
s3api() { aws s3api --endpoint-url "$R2_ENDPOINT" "$@"; }

docker compose exec -T db pg_dump -U hire -d hire -Fc > "$WORKDIR/hire-state.dump"

size=$(stat -c %s "$WORKDIR/hire-state.dump")
echo "dump-state: dump size $size bytes"
if [ "$size" -lt 10240 ]; then
  echo "dump-state: dump is suspiciously small (<10 KB) - refusing to overwrite good state" >&2
  exit 1
fi

( cd "$WORKDIR" && sha256sum hire-state.dump > hire-state.dump.sha256 )
sha=$(cut -d ' ' -f 1 "$WORKDIR/hire-state.dump.sha256")

cat > "$WORKDIR/state-meta.json" <<EOF
{"dumped_at":"$(date -u +%Y-%m-%dT%H:%M:%SZ)","bytes":$size,"sha256":"$sha","run_id":"${GITHUB_RUN_ID:-local}","sha_ref":"${GITHUB_SHA:-local}"}
EOF

# Rotate: keep exactly one previous generation for rollback.
if s3api head-object --bucket "$R2_BUCKET" --key "$KEY" >/dev/null 2>&1; then
  s3 cp "s3://$R2_BUCKET/$KEY" "s3://$R2_BUCKET/line13/state/hire-state.prev.dump"
  s3 cp "s3://$R2_BUCKET/$KEY.sha256" "s3://$R2_BUCKET/line13/state/hire-state.prev.dump.sha256" || true
fi

s3 cp "$WORKDIR/hire-state.dump" "s3://$R2_BUCKET/$KEY"
s3 cp "$WORKDIR/hire-state.dump.sha256" "s3://$R2_BUCKET/$KEY.sha256"
s3 cp "$WORKDIR/state-meta.json" "s3://$R2_BUCKET/line13/state/state-meta.json"

echo "dump-state: saved s3://$R2_BUCKET/$KEY (sha256 $sha)"
