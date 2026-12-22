#!/usr/bin/env bash
# Runs the Leads tab on this computer with your real keys, apart from the
# hosted server and from any installed Iris. Use it before a release.
#
#   scripts/try-leads.sh
#
# Open http://127.0.0.1:8799/leads, run a niche, then press Ctrl+C here: it
# prints what watching cost and which limits Google named. Everything it
# saves is in ~/iris-try, which can be deleted.
set -euo pipefail
cd "$(dirname "$0")/../iris"
dir=${IRIS_TRY_DIR:-$HOME/iris-try}
mkdir -p "$dir"/{in,out,data}
chmod 700 "$dir"

python3 - "$dir" <<'PY'
import json, sys
d = sys.argv[1]
c = json.load(open("iris.hosted.example.json"))
for k in ("public_host", "public_scheme", "caps", "retention", "min_free_disk"):
    c.pop(k, None)
c.update(input_root=d + "/in", output_root=d + "/out", data_root=d + "/data", listen="127.0.0.1:8799",
         contact_url="https://github.com/shtmthw/Iris", contact_email="")
c["keys"].update(file="", cache_fetched=False)
json.dump(c, open(d + "/iris.json", "w"), indent=2)
PY

# The keys: this computer's key server when it has one, else the keys file
# (~/.config/iris/keys.json). Nothing is printed or copied.
ks=$HOME/.config/iris-keyserver
if [ -z "${IRIS_KEYSERVER_URL:-}" ] && [ -r "$ks/server-url" ]; then
  IRIS_KEYSERVER_URL=$(tr -d '[:space:]' <"$ks/server-url")
  export IRIS_KEYSERVER_URL
fi
if [ -z "${IRIS_KEYSERVER_TOKEN:-}" ] && [ -r "$ks/token.env" ]; then
  IRIS_KEYSERVER_TOKEN=$(sed -n 's/^KEYSERVER_TOKEN=//p' "$ks/token.env" | tr -d "\"'[:space:]")
  export IRIS_KEYSERVER_TOKEN
fi

echo "building..."
# Memory cap: the Anthropic SDK build can exhaust the RAM (CLAUDE.md).
cap=()
if systemd-run --user --scope --quiet true 2>/dev/null; then
  cap=(systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0)
fi
"${cap[@]}" env GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" go build -o "$dir/iris" ./cmd/iris

log=$dir/data/logs/iris.log
from=$(wc -l 2>/dev/null <"$log" || echo 0)
echo "open http://127.0.0.1:8799/leads   (Ctrl+C here when the run is done)"
trap : INT
"$dir/iris" serve -config "$dir/iris.json" 2>"$dir/stderr.log" || tail -5 "$dir/stderr.log"

python3 - "$log" "$from" <<'PY'
import collections, json, sys
calls, tokens, limits, other = collections.Counter(), collections.Counter(), collections.Counter(), []
for line in open(sys.argv[1]).readlines()[int(sys.argv[2]):]:
    try:
        e = json.loads(line)
    except ValueError:
        continue
    m = e.get("msg", "")
    if m == "llm: call":
        k = (e.get("purpose"), e.get("model"))
        calls[k] += 1
        tokens[k] += e.get("in_tokens", 0) + e.get("out_tokens", 0)
    elif m == "leads: watching goes to the next model":
        limits[(e.get("limited"), e.get("why"))] += 1
    elif m.startswith(("leads: videos are watched", "lead websites", "lead run", "lead videos not", "lead batch")):
        other.append(line.strip())
print("\nAI calls:")
for k in sorted(calls, key=str):
    print(f"  {k[0]} on {k[1]}: {calls[k]} calls, about {tokens[k] // calls[k]} tokens each")
print("Google limits:" if limits else "Google limits: none")
for (m, why), n in limits.most_common():
    print(f"  {n}x {m}: {why}")
print("\n".join(other))
PY
