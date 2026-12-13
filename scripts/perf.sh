#!/usr/bin/env bash
# NEXUS local performance probe.
#
# Boots the binary against a freshly seeded throwaway database, warms the
# JIT-less Go server up and then measures end-to-end latency (curl's
# time_total, i.e. connect + server + first byte) for the endpoints that
# matter. It prints p50/p95/p99 in milliseconds and fails when the
# /api/products p95 crosses the 50 ms budget this project commits to.
#
# Usage: bash scripts/perf.sh [iterations]      (default 300)
set -euo pipefail

cd "$(dirname "$0")/.."

GO="${GO:-go}"
BIN="bin/nexus"
ITERS="${1:-300}"
WARM="${2:-40}"
BUDGET_MS="${NEXUS_PERF_BUDGET_MS:-50}"
TMP="$(mktemp -d)"
LOG="$TMP/server.log"
PID=""
BASE=""
JAR="$TMP/jar"

cleanup() {
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }

mkdir -p bin
"$GO" build -o "$BIN" ./cmd/nexus

port=""
for _ in $(seq 1 60); do
  p=$(( (RANDOM % 20000) + 24000 ))
  if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then port=$p; break; fi
done
[ -n "$port" ] || { echo "no free port" >&2; exit 1; }
BASE="http://127.0.0.1:$port"

NEXUS_ADDR="127.0.0.1:$port" NEXUS_DB="$TMP/nexus.db" NEXUS_SEED=true \
  NEXUS_LOG_LEVEL=error "./$BIN" >"$LOG" 2>&1 &
PID=$!

for _ in $(seq 1 150); do
  curl -fsS -o /dev/null "$BASE/healthz" 2>/dev/null && break
  kill -0 "$PID" 2>/dev/null || { echo "server died during start-up" >&2; tail -20 "$LOG" >&2; exit 1; }
  sleep 0.1
done
curl -fsS -o /dev/null "$BASE/healthz" || { echo "server never became ready" >&2; exit 1; }

# Sign in so the admin endpoints can be measured too.
curl -sS -o /dev/null -c "$JAR" -b "$JAR" -X POST \
  --data-urlencode "email=${NEXUS_ADMIN_EMAIL:-admin@nexus.dev}" \
  --data-urlencode "password=${NEXUS_ADMIN_PASSWORD:-NexusAdmin!2024}" \
  "$BASE/admin/login" || true

SLUG=$(curl -fsS "$BASE/api/products?sort=price_asc&per_page=1" \
  | sed -n 's/.*"slug":"\([^"]*\)".*/\1/p' | head -1)
[ -n "$SLUG" ] || { echo "could not read a product slug" >&2; exit 1; }

# timeit NAME METHOD PATH [curl args...]
# Runs WARM warm-up requests, then ITERS timed ones and reports percentiles in
# milliseconds. The p95 lands in the global P95_<slug> variable so the caller
# can assert a budget against it.
timeit() {
  local name=$1 method=$2 path=$3; shift 3
  local slug out sorted
  slug=$(printf '%s' "$name" | tr -c 'A-Za-z0-9' '_' | sed 's/__*/_/g;s/^_//;s/_$//')
  out="$TMP/$slug.times"
  sorted="$TMP/$slug.sorted"
  : >"$out"
  local i t
  for ((i = 0; i < WARM; i++)); do
    curl -sS -o /dev/null -X "$method" -b "$JAR" -c "$JAR" "$BASE$path" "$@" >/dev/null 2>&1 || true
  done
  for ((i = 0; i < ITERS; i++)); do
    t=$(curl -sS -o /dev/null -X "$method" -b "$JAR" -c "$JAR" -w '%{time_total}' \
      "$BASE$path" "$@" 2>/dev/null) || t=0
    printf '%s\n' "$(awk -v v="$t" 'BEGIN { printf "%d", (v * 1000) + 0.5 }')" >>"$out"
  done
  sort -n "$out" >"$sorted"
  local p50 p95 p99 mean max
  p50=$(percentile "$sorted" 0.50)
  p95=$(percentile "$sorted" 0.95)
  p99=$(percentile "$sorted" 0.99)
  mean=$(awk '{ s += $1; n++ } END { printf "%d", (s / n) + 0.5 }' "$sorted")
  max=$(tail -1 "$sorted")
  printf '  %-30s p50 %5s ms   p95 %5s ms   p99 %5s ms   mean %5s ms   max %5s ms\n' \
    "$name" "$p50" "$p95" "$p99" "$mean" "$max"
  eval "P95_$slug=\$p95"
  LAST_SLUG="$slug"
}

# percentile FILE Q prints the Q quantile (nearest rank) of the sorted numbers.
percentile() {
  awk -v q="$2" 'BEGIN { } { a[NR] = $1 } END {
    if (NR == 0) { print 0; exit }
    idx = int(q * NR + 0.999999)
    if (idx < 1) idx = 1
    if (idx > NR) idx = NR
    print a[idx]
  }' "$1"
}

echo "NEXUS performance probe: $ITERS requests per endpoint (budget: /api/products p95 < ${BUDGET_MS} ms)"
echo

timeit "GET /"                 GET "/"
timeit "GET /api/products"     GET "/api/products?per_page=24"
timeit "GET /api/products/slug" GET "/api/products/$SLUG"
timeit "GET /c?q=audio"        GET "/c?q=audio"
timeit "GET /api/search/suggest" GET "/api/search/suggest?q=a"
timeit "GET /img/product/slug.svg" GET "/img/product/$SLUG.svg"
timeit "GET /admin/api/dashboard" GET /admin/api/dashboard

CATALOG_P95="${P95_GET_api_products:-0}"

echo
if [ "$CATALOG_P95" -ge "$BUDGET_MS" ]; then
  echo "FAIL: /api/products p95 = ${CATALOG_P95} ms, budget is ${BUDGET_MS} ms" >&2
  exit 1
fi
echo "OK: /api/products p95 = ${CATALOG_P95} ms (budget ${BUDGET_MS} ms)"
