#!/usr/bin/env bash
# End-to-end test of install.sh on a throwaway Linux or macOS VM (the CI
# runners). It installs Iris for the current user, so never run it on a
# machine you use.
#
#   install/test/e2e.sh <dist dir> <keyserver binary> <cloudflared binary>
#
# The dist dir holds iris-<os>-<arch> and install.sh. A key server with fake
# keys runs behind a Cloudflare quick tunnel, so the install uses a real
# https URL, and a stub stands in for OpenRouter's model list.
set -euo pipefail

DIST=$(cd "$1" && pwd)
KEYSERVER=$2
CLOUDFLARED=$3
HERE=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
OS=$(uname -s)
PIDS=()

OR_KEY=e2e-or-key-AAAA1111
PX1=e2e-px-key-BBBB2222
PX2=e2e-px-key-CCCC3333
YT=e2e-yt-key-DDDD4444
FAKE_KEYS=("$OR_KEY" "$PX1" "$PX2" "$YT")

if [ "$OS" = Darwin ]; then
  APP="$HOME/Library/Application Support/Iris"
  LABEL=org.shtmthw.iris
  PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
else
  APP="${XDG_DATA_HOME:-$HOME/.local/share}/iris"
fi
APPLOG="$APP/data/logs/iris.log"

step() { printf '\n\033[1m--- %s\033[0m\n' "$*"; }
pass() { printf '\033[32mPASS\033[0m %s\n' "$*"; }
dump() {
  echo "::group::logs"
  for f in "$WORK"/*.log "$APPLOG" "$APP/data/launchd.log"; do
    [ -f "$f" ] && { echo "== $f"; tail -60 "$f"; }
  done
  [ "$OS" = Linux ] && systemctl --user status iris.service --no-pager 2>&1 | tail -20 || true
  echo "::endgroup::"
}
fail() { printf '\033[31mFAIL\033[0m %s\n' "$*"; dump; exit 1; }
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

bg() { # name, command...
  local name=$1; shift
  "$@" >"$WORK/$name.log" 2>&1 &
  PIDS+=($!)
}

wait_for() { # seconds, description, command...
  local n=$1 what=$2; shift 2
  for _ in $(seq "$n"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done
  fail "$what (waited ${n}s)"
}

mode_of() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }  # GNU first: BSD's -f means something else on Linux
dashboard_up() { curl -fs -o /dev/null "http://127.0.0.1:$1/"; }
dashboard_down() { ! curl -fs -o /dev/null --max-time 2 "http://127.0.0.1:$1/"; }
serve_pid() { pgrep -f "$APP/bin/iris serve" | head -1; }

status_field() { # port, python expression over the /keys/status JSON as r
  curl -fs "http://127.0.0.1:$1/keys/status" | python3 -c "import json,sys; r=json.load(sys.stdin); print($2)"
}

install_iris() {
  IRIS_DOWNLOAD=http://127.0.0.1:28911 IRIS_LLM_BASE_URL=http://127.0.0.1:28913/api/v1 IRIS_NO_BROWSER=1 \
    sh "$DIST/install.sh" "$@"
}

restart_service() {
  if [ "$OS" = Darwin ]; then launchctl kickstart -k "gui/$(id -u)/$LABEL"
  else systemctl --user restart iris.service
  fi
}

step "Test servers"
bg dist python3 -m http.server 28911 --bind 127.0.0.1 --directory "$DIST"
bg stub python3 "$HERE/stub_openrouter.py" 28913
cat >"$WORK/keys.json" <<EOF
{"version": 1, "keys": {"openrouter": ["$OR_KEY", "", ""], "pixabay": ["$PX1", "$PX2", ""], "youtube": ["$YT"]}}
EOF
chmod 600 "$WORK/keys.json"
# The key server requires a bearer token (HOSTING.md 2.8), so keys load only
# if the installer saved it and Iris sends it.
TOKEN=e2e-token-Zx3v-kq9_TT0b1mXy2LpQ8rS7uVwA4cD
export KEYSERVER_TOKEN=$TOKEN KEYSERVER_TOKEN_MODE=required
FAKE_KEYS+=("$TOKEN") # allowed only in the keys file, like the keys
bg keyserver "$KEYSERVER" --file "$WORK/keys.json" --listen 127.0.0.1:6969 --path /k-e2e-test
KS_PID=${PIDS[${#PIDS[@]}-1]}
# trycloudflare.com rate-limits quick tunnels (HTTP 429), and the CI VMs share
# addresses: retry with back-off.
TUNNEL=""
# trycloudflare.com answers 429 for minutes when runners sharing an address
# just made tunnels: back off up to 3 minutes a try, 8 tries.
for attempt in 1 2 3 4 5 6 7 8; do
  bg cloudflared "$CLOUDFLARED" tunnel --no-autoupdate --url http://127.0.0.1:6969
  CF_PID=${PIDS[${#PIDS[@]}-1]}
  for _ in $(seq 60); do
    TUNNEL=$(grep -oE 'https://[a-z0-9-]+\.trycloudflare\.com' "$WORK/cloudflared.log" | head -1 || true)
    [ -n "$TUNNEL" ] && break
    kill -0 "$CF_PID" 2>/dev/null || break   # cloudflared gave up (e.g. 429)
    sleep 1
  done
  [ -n "$TUNNEL" ] && break
  kill "$CF_PID" 2>/dev/null || true
  wait_s=$((attempt * 30 > 180 ? 180 : attempt * 30))
  echo "quick tunnel attempt $attempt failed: $(grep -m1 -E 'failed|ERR' "$WORK/cloudflared.log" || echo timeout); retrying in ${wait_s}s"
  sleep $wait_s
done
[ -n "$TUNNEL" ] || fail "no quick tunnel URL after 8 attempts"
# Ask public DNS until the new name exists before the system resolver looks it
# up: macOS caches "no such name" for a long time.
host=${TUNNEL#https://}
wait_for 180 "quick tunnel name in public DNS" sh -c "dig +short @1.1.1.1 $host | grep -q ."
flush_dns() { [ "$OS" = Darwin ] && { sudo dscacheutil -flushcache; sudo killall -HUP mDNSResponder; } 2>/dev/null || true; }
flush_dns
ok=""
for i in $(seq 60); do
  [ "$(curl -s --max-time 5 "$TUNNEL/healthz")" = ok ] && { ok=1; break; }
  [ $((i % 10)) -eq 0 ] && flush_dns
  sleep 3
done
[ -n "$ok" ] || fail "quick tunnel answering /healthz (waited 180s)"
SERVER="$TUNNEL/k-e2e-test"
curl -fs -H "Authorization: Bearer $TOKEN" "$SERVER" | grep -q "$OR_KEY" || fail "key document not served through the tunnel"
[ "$(curl -s -o /dev/null -w '%{http_code}' "$SERVER")" = 404 ] || fail "the key server served keys without the token"
pass "key server with fake keys at $TUNNEL (https); 404 without the token"

step "Port fallback: 47812 is taken before installing"
bg blocker python3 -c 'import socket,time; s=socket.socket(); s.bind(("127.0.0.1",47812)); s.listen(); time.sleep(10**6)'
wait_for 10 "port blocker listening" python3 -c 'import socket; socket.create_connection(("127.0.0.1", 47812), 1)'
pass "47812 is in use"

step "Install"
install_iris "$SERVER" "$TOKEN" | tee "$WORK/install1.log" || fail "installer exited non-zero"
grep -q 'dashboard on port 47813' "$WORK/install1.log" || fail "installer did not move to port 47813"
PORT=47813
dashboard_up $PORT || fail "dashboard not answering on $PORT"
pass "installed; dashboard on 127.0.0.1:$PORT (47812 was busy)"

step "Install result"
for f in "$APP/bin/iris" "$APP/bin/ffmpeg" "$APP/bin/ffprobe" "$APP/iris.json"; do [ -x "$f" ] || [ -f "$f" ] || fail "missing $f"; done
ffv=$("$APP/bin/ffmpeg" -hide_banner -version | head -1)
echo "  $ffv"
grep -qE 'version (N-|([6-9]|[1-9][0-9])\.)' <<<"$ffv" || fail "bundled ffmpeg is older than 6"
[ "$(mode_of "$APP/iris.json")" = 600 ] || fail "config is not mode 600"
pass "program, ffmpeg (6 or newer) and ffprobe in place; config mode 600"
python3 - "$APP/iris.json" <<'PY' || fail "config does not match Matt's settings"
import json, sys
c = json.load(open(sys.argv[1]))
assert c["keep_unknown_licence_videos"] is True and c["keep_unknown_licence_images"] is True, "unlicensed media not kept"
assert c["client_mode"] is True and c["disabled_sources"] == [], "sources/client mode differ"
assert c["form"]["clip_max"] == 15 and c["form"]["image_max_results"] == 5, "form defaults differ"
assert c.get("leads", {}).get("enabled", False) is False, "leads must stay off in team installs (LEADS.md 2)"
assert not c.get("public_host"), "team installs must not set public_host (HOSTING.md 6)"
assert "server_token" not in c.get("keys", {}), "the key server token must not be in iris.json"
PY
pass "config keeps unlicensed videos and images, with Matt's form defaults; leads off; no public_host"
[ "$(mode_of "$APP/keys.json")" = 600 ] || fail "keys file is not mode 600"
python3 - "$APP/keys.json" "$TOKEN" <<'PY' || fail "the key server token is not in the keys file"
import json, sys
assert json.load(open(sys.argv[1])).get("server_token") == sys.argv[2]
PY
grep -q "$TOKEN" "$APP/iris.json" "$APP/data/logs/iris.log" && fail "the key server token leaked into the config or the log"
[ "$(status_field $PORT 'r.get("key_server_token")')" = set ] || fail "key status does not say the token is set"
curl -fs "http://127.0.0.1:$PORT/keys/status" | grep -q "$TOKEN" && fail "key status shows the token"
grep -q "$TOKEN" "$WORK/keyserver.log" && fail "the key server logged the token"
pass "key server token (required mode) saved in the keys file (mode 600), kept out of iris.json, both logs and the dashboard"
origin=$(status_field $PORT 'r["origin"]')
case "$origin" in "Keys from the key server"*) ;; *) fail "keys did not come from the server: $origin" ;; esac
[ "$(status_field $PORT '[s for s in r["services"] if s["service"]=="openrouter"][0]["slots"][0]["state"]')" = in_use ] || fail "openrouter slot 1 not in use"
[ "$(status_field $PORT '[s for s in r["services"] if s["service"]=="pixabay"][0]["slots"][1]["state"]')" = ready ] || fail "pixabay slot 2 not ready"
pass "keys loaded from the key server ($origin)"
# The dashboard is an app: / is its page, and /api/ui/home is what the
# form shows (whether requests are accepted, and the tabs).
curl -fs "http://127.0.0.1:$PORT/" | grep -q '<div id="root">' || fail "dashboard page missing"
home=$(curl -fs "http://127.0.0.1:$PORT/api/ui/home") || fail "form page data missing"
why=$(python3 -c 'import json,sys; h=json.load(sys.stdin); print("" if h["Available"] else (h["Why"] or "unavailable"))' <<<"$home")
case "$why" in "") ;; *"No OpenRouter API key"*) fail "dashboard says there is no LLM key" ;; *) fail "form page says new requests are unavailable: $why" ;; esac
[ "$(python3 -c 'import json,sys; print(json.load(sys.stdin)["LeadsOn"])' <<<"$home")" = False ] || fail "the Leads tab is on in a team install"
[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/leads")" = 404 ] || fail "/leads answers in a team install"
grep -q 'stub: .*"GET /api/v1/models' "$WORK/stub.log" || fail "the startup model check did not reach the stub"
pass "dashboard accepts requests; startup model check passed"

step "Starts at login/boot"
if [ "$OS" = Darwin ]; then
  [ -f "$PLIST" ] || fail "LaunchAgent missing"
  plutil -extract RunAtLoad raw "$PLIST" | grep -q true || fail "RunAtLoad is not set"
  plutil -extract KeepAlive raw "$PLIST" | grep -q true || fail "KeepAlive is not set"
  launchctl print "gui/$(id -u)/$LABEL" | grep -q 'state = running' || fail "LaunchAgent not running"
  pass "LaunchAgent $LABEL loaded, RunAtLoad and KeepAlive set"
else
  [ "$(systemctl --user is-enabled iris.service)" = enabled ] || fail "iris.service not enabled"
  [ "$(systemctl --user is-active iris.service)" = active ] || fail "iris.service not active"
  loginctl show-user "$(id -un)" -p Linger | grep -q 'Linger=yes' || fail "linger is off: Iris would wait for a login"
  pass "systemd user service enabled and active; linger on (starts at boot)"
fi

step "Restarts after a crash"
old=$(serve_pid); [ -n "$old" ] || fail "no serve process found"
kill -9 "$old"
wait_for 60 "a new serve process" sh -c "p=\$(pgrep -f '$APP/bin/iris serve' | head -1); [ -n \"\$p\" ] && [ \"\$p\" != $old ]"
wait_for 60 "dashboard back after the crash" dashboard_up $PORT
pass "killed pid $old; it came back as pid $(serve_pid)"

step "Comes back after a reboot or login"
if [ "$OS" = Darwin ]; then
  # Logging in loads the LaunchAgent: unload it, then load it the way login does.
  launchctl bootout "gui/$(id -u)/$LABEL"
  wait_for 30 "Iris stopped" dashboard_down $PORT
  launchctl bootstrap "gui/$(id -u)" "$PLIST"
else
  # Booting starts the user manager (linger), which starts default.target.
  sudo systemctl restart "user@$(id -u).service"
fi
wait_for 90 "dashboard back after the simulated boot" dashboard_up $PORT
pass "back on port $PORT"

step "Starts with the key server down (Matt's PC off)"
kill "$KS_PID"; sleep 1
restart_service
wait_for 90 "dashboard up without the key server" dashboard_up $PORT
origin=$(status_field $PORT 'r["origin"]')
case "$origin" in "Keys from the keys file"*"key server didn't answer"*) ;; *) fail "unexpected origin: $origin" ;; esac
[ "$(status_field $PORT '[s for s in r["services"] if s["service"]=="openrouter"][0]["slots"][0]["state"]')" = in_use ] || fail "cached openrouter key not used"
pass "$origin"
bg keyserver2 "$KEYSERVER" --file "$WORK/keys.json" --listen 127.0.0.1:6969 --path /k-e2e-test

step "Update by running the command again"
mkdir -p "$HOME/Iris" && echo keep >"$HOME/Iris/e2e-marker"
install_iris "$SERVER" >"$WORK/install2.log" 2>&1 || fail "second install failed"
grep -q "dashboard on port $PORT" "$WORK/install2.log" || fail "the update changed the port"
dashboard_up $PORT || fail "dashboard not up after the update"
[ -f "$HOME/Iris/e2e-marker" ] || fail "the update removed files in ~/Iris"
case "$(status_field $PORT 'r["origin"]')" in "Keys from the key server"*) ;; *) fail "keys not from the server after the update" ;; esac
pass "updated in place on port $PORT; ~/Iris kept"

step "No key outside the cached keys file"
leaks=0
while IFS= read -r -d '' f; do
  [ "$f" = "$APP/keys.json" ] && continue
  for k in "${FAKE_KEYS[@]}"; do
    if grep -qF "$k" "$f" 2>/dev/null; then echo "  key in $f"; leaks=$((leaks + 1)); fi
  done
done < <(find "$APP" "$HOME/Iris" -type f -print0)
[ "$leaks" -eq 0 ] || fail "$leaks key copies outside keys.json"
[ "$(mode_of "$APP/keys.json")" = 600 ] || fail "cached keys file is not mode 600"
pass "keys only in $APP/keys.json (mode 600)"

step "Uninstall"
install_iris --uninstall >"$WORK/uninstall.log" 2>&1 || fail "uninstall failed"
wait_for 20 "dashboard stopped" dashboard_down $PORT
[ ! -e "$APP" ] || fail "$APP still exists"
if [ "$OS" = Darwin ]; then
  [ ! -e "$PLIST" ] || fail "LaunchAgent left behind"
  launchctl print "gui/$(id -u)/$LABEL" >/dev/null 2>&1 && fail "LaunchAgent still loaded"
else
  systemctl --user cat iris.service >/dev/null 2>&1 && fail "iris.service left behind"
fi
[ -f "$HOME/Iris/e2e-marker" ] || fail "uninstall removed ~/Iris"
pass "removed program and autostart; ~/Iris kept"

printf '\n\033[32mAll installer checks passed on %s\033[0m\n' "$OS $(uname -m)"
