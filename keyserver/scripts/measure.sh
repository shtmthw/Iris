#!/usr/bin/env bash
# Builds the release binary, prints its size, serves 1,000 GETs and prints
# VmRSS and VmHWM. Fails when a KEY-SERVER.md section 2 target is missed.
set -euo pipefail
cd "$(dirname "$0")/.."

MAX_BINARY=$((400 * 1024))   # bytes
MAX_IDLE_RSS=2048            # KiB, VmRSS while idle
MAX_LOAD_HWM=3072            # KiB, VmHWM after the load

cargo build --release --quiet
bin=target/release/keyserver
size=$(stat -c %s "$bin")
echo "binary: $size bytes ($((size / 1024)) KiB)"

tmp=$(mktemp -d)
trap 'kill "$pid" 2>/dev/null || true; rm -rf "$tmp"' EXIT
cp ../clipfinder/keys.example.json "$tmp/keys.json"
chmod 600 "$tmp/keys.json"
port=$((20000 + RANDOM % 20000))
"$bin" --file "$tmp/keys.json" --listen "127.0.0.1:$port" 2>/dev/null &
pid=$!
for _ in $(seq 50); do
  curl -sf "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 && break
  sleep 0.1
done

kib() { awk -v k="$1" '$1 == k":" {print $2}' "/proc/$pid/status"; }
idle=$(kib VmRSS)
echo "idle:  VmRSS ${idle} KiB (RssAnon $(kib RssAnon) KiB own, RssFile $(kib RssFile) KiB shared binary and libc pages)"

args=()
for _ in $(seq 1000); do args+=(-o /dev/null "http://127.0.0.1:$port/keys"); done
curl -sf --parallel --parallel-max 8 "${args[@]}"
echo "load:  VmRSS $(kib VmRSS) KiB, VmHWM $(kib VmHWM) KiB, threads $(kib Threads)"

fail=0
[ "$size" -le "$MAX_BINARY" ] || { echo "FAIL: binary over 400 KiB"; fail=1; }
[ "$idle" -le "$MAX_IDLE_RSS" ] || { echo "FAIL: idle VmRSS over 2 MiB"; fail=1; }
[ "$(kib VmHWM)" -le "$MAX_LOAD_HWM" ] || { echo "FAIL: VmHWM over 3 MiB"; fail=1; }
[ "$(kib Threads)" -eq 1 ] || { echo "FAIL: more than one thread"; fail=1; }
[ "$fail" -eq 0 ] && echo "ok: all targets met"
exit "$fail"
