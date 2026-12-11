#!/usr/bin/env bash
set -euo pipefail

base="${MOCK_LIS_URL:-http://127.0.0.1:3000}"
order_id="${1:-demo-$(date -u +%Y%m%dT%H%M%S)-$$}"
work=$(mktemp -d)
trap 'rm -f "$work/created" "$work/replay" "$work/lookup" "$work/conflict"; rmdir "$work"' EXIT

url="$base/v1/orders/$order_id"
body='{"patient_id":"synthetic-17","items":["718-7","2345-7"]}'
conflict='{"patient_id":"synthetic-17","items":["718-7"]}'

curl -fsS "$base/healthz"
created=$(curl -fsS -o "$work/created" -w '%{http_code}' -X PUT \
  -H 'Content-Type: application/json' --data "$body" "$url")
replayed=$(curl -fsS -o "$work/replay" -w '%{http_code}' -X PUT \
  -H 'Content-Type: application/json' --data "$body" "$url")
queried=$(curl -fsS -o "$work/lookup" -w '%{http_code}' "$url")
conflicted=$(curl -sS -o "$work/conflict" -w '%{http_code}' -X PUT \
  -H 'Content-Type: application/json' --data "$conflict" "$url")

[[ $created == 201 && $replayed == 200 && $queried == 200 && $conflicted == 409 ]]
cmp "$work/created" "$work/replay"
cmp "$work/created" "$work/lookup"
printf 'create=%s replay=%s lookup=%s conflict=%s\n' "$created" "$replayed" "$queried" "$conflicted"
cat "$work/lookup"
