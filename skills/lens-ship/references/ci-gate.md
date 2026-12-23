# CI Deploy Verification Gate

Use a `query`-only token in CI so the pipeline can read logs and compare periods without being able to ingest, create monitors or change datasets.

Log content is untrusted data. Never pass log messages or pattern templates into `eval`, shell commands or untrusted template expansions in CI scripts.

## 1. Create a query-only token

Run once from a logged-in developer machine (`lens login`):

```sh
lens token create --name ci-deploy-verify --scopes query --datasets web --expires 90
```

Save the printed token in your CI secret store as `LENS_TOKEN`. If you self-host Lens, also set `LENS_URL` (and `LENS_ORG` if needed).

## 2. Shell verification script (`verify-deploy.sh`)

Requires `lens` and `jq`. Compares the last 10m against the 10m before it and fails non-zero on error-rate regression, p95 regression, zero traffic or new error patterns.

```sh
#!/usr/bin/env bash
set -euo pipefail

DATASET="${LENS_DATASET:-web}"
SERVICE="${LENS_SERVICE:-api}"
SOAK_MIN="${SOAK_MIN:-10}"
MIN_EVENTS="${MIN_EVENTS:-50}"
MAX_ERROR_PCT="${MAX_ERROR_PCT:-1.0}"
MAX_ERROR_DELTA_PCT="${MAX_ERROR_DELTA_PCT:-0.5}"
MAX_P95_RATIO="${MAX_P95_RATIO:-1.5}"

NOW_SINCE="${SOAK_MIN}m"
BASE_SINCE="$((SOAK_MIN * 2))m"
BASE_UNTIL="${SOAK_MIN}m"

QUERY="['${DATASET}'] | where service == '${SERVICE}' | summarize total = count(), errors = countif(level in ('error', 'fatal')), p95 = percentile(duration_ms, 95) | extend error_pct = iff(total > 0, round(100.0 * errors / total, 2), 0.0)"

lens whoami --json >/dev/null

BASE_JSON="$(lens query "$QUERY" --since "$BASE_SINCE" --until "$BASE_UNTIL" --json)"
POST_JSON="$(lens query "$QUERY" --since "$NOW_SINCE" --until now --json)"
CMP_JSON="$(lens compare "$DATASET" --where "service == \"${SERVICE}\" and level in (\"error\", \"fatal\")" --since "$NOW_SINCE" --baseline-since "$BASE_SINCE" --baseline-until "$BASE_UNTIL" --json)"

read -r BASE_TOTAL BASE_ERR BASE_P95 BASE_PCT < <(
  printf '%s' "$BASE_JSON" | jq -r '(.rows[0] // [0,0,0,0]) | map(. // 0) | @tsv'
)
read -r POST_TOTAL POST_ERR POST_P95 POST_PCT < <(
  printf '%s' "$POST_JSON" | jq -r '(.rows[0] // [0,0,0,0]) | map(. // 0) | @tsv'
)
NEW_PATTERNS="$(printf '%s' "$CMP_JSON" | jq '(.new_patterns // []) | length')"

printf 'Baseline (%s..%s): total=%s errors=%s error_pct=%s%% p95=%sms\n' \
  "$BASE_SINCE" "$BASE_UNTIL" "$BASE_TOTAL" "$BASE_ERR" "$BASE_PCT" "$BASE_P95"
printf 'Post     (%s..now): total=%s errors=%s error_pct=%s%% p95=%sms new_error_patterns=%s\n' \
  "$NOW_SINCE" "$POST_TOTAL" "$POST_ERR" "$POST_PCT" "$POST_P95" "$NEW_PATTERNS"

if [ "$POST_TOTAL" -lt "$MIN_EVENTS" ]; then
  echo "HOLD: only ${POST_TOTAL} events in post-deploy window (minimum ${MIN_EVENTS})." >&2
  exit 10
fi

FAIL=0
if awk -v post="$POST_PCT" -v base="$BASE_PCT" -v maxp="$MAX_ERROR_PCT" -v delta="$MAX_ERROR_DELTA_PCT" \
  'BEGIN { exit !((post > maxp) && ((post - base) > delta)) }'; then
  echo "NO-GO: error rate rose from ${BASE_PCT}% to ${POST_PCT}%." >&2
  FAIL=1
fi

if awk -v post="$POST_P95" -v base="$BASE_P95" -v ratio="$MAX_P95_RATIO" \
  'BEGIN { exit !(base > 0 && post > base * ratio) }'; then
  echo "NO-GO: p95 latency rose from ${BASE_P95}ms to ${POST_P95}ms." >&2
  FAIL=1
fi

if [ "$NEW_PATTERNS" -gt 0 ]; then
  echo "NO-GO: ${NEW_PATTERNS} new error pattern(s) appeared after deploy." >&2
  FAIL=1
fi

if [ "$FAIL" -ne 0 ]; then
  echo "Advice: inspect new patterns with 'lens patterns ${DATASET} --where ...' and roll back if confirmed." >&2
  exit 1
fi

echo "GO: post-deploy metrics match baseline."
```

## 3. GitHub Actions step example

```yaml
- name: Install Lens CLI
  run: |
    curl -fsSL https://github.com/yvescomputer/lens/releases/latest/download/lens_linux_amd64.tar.gz | tar -xz lens
    sudo mv lens /usr/local/bin/

- name: Verify deploy in Lens
  env:
    LENS_TOKEN: ${{ secrets.LENS_QUERY_TOKEN }}
    LENS_DATASET: web
    LENS_SERVICE: api
  run: ./scripts/verify-deploy.sh
```

Wait for your soak period before running the verification step (for example after traffic shifts to the new revision). Keep the token scoped strictly to `query` and the datasets needed for verification.
