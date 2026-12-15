#!/bin/sh
# Iris (Iris) installer for Linux and macOS.
#
#   curl -fsSL https://github.com/shtmthw/Iris/releases/latest/download/install.sh | sh -s -- '<key server URL>' ['<client id>' '<client secret>']
#
# The optional client id and secret are the key server's Cloudflare Access
# service token (HOSTING.md 2.8). They go into the keys file (mode 0600),
# never into iris.json.
#
# Downloads Iris and ffmpeg/ffprobe (6 or newer), writes the config, and starts
# the dashboard on localhost now and at every login/boot. Running it again
# updates everything in place and keeps your clips. Matt gives the team the
# key server URL; it is never stored in the repo.
#
#   ... | sh -s -- --uninstall      removes the service and the program (keeps ~/Iris)
set -eu

REPO="shtmthw/Iris"
# The two download bases can be overridden for testing only.
DOWNLOAD="${IRIS_DOWNLOAD:-https://github.com/$REPO/releases/latest/download}"
FFMPEG_RELEASE="${IRIS_FFMPEG_DOWNLOAD:-https://github.com/eugeneware/ffmpeg-static/releases/download/b6.1.1}"
PORTS="47812 47813 47814 47815 47816 47817 47818 47819 47820"
SCORE_MODEL="meta/muse-ember-1.1:free"
STEER_MODEL="meta/muse-ember-1.1:free"

say() { printf '\033[1m==> %s\033[0m\n' "$*"; }
die() { printf 'Iris install failed: %s\n' "$*" >&2; exit 1; }

os=$(uname -s)
case "$os" in
  Linux)  APP="${XDG_DATA_HOME:-$HOME/.local/share}/iris"; goos=linux ;;
  Darwin) APP="$HOME/Library/Application Support/Iris"; goos=darwin ;;
  *) die "unsupported system $os (use install.ps1 on Windows)" ;;
esac
case "$(uname -m)" in
  x86_64|amd64)  goarch=amd64; ffarch=x64 ;;
  aarch64|arm64) goarch=arm64; ffarch=arm64 ;;
  *) die "unsupported CPU $(uname -m)" ;;
esac
OUT="$HOME/Iris"
BIN="$APP/bin"
CFG="$APP/iris.json"
LABEL="org.shtmthw.iris"
UNIT="$HOME/.config/systemd/user/iris.service"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"

stop_service() {
  if [ "$goos" = linux ] && command -v systemctl >/dev/null 2>&1; then
    systemctl --user stop iris.service 2>/dev/null || true
  elif [ "$goos" = darwin ]; then
    launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
  fi
  pkill -f "$BIN/iris serve" 2>/dev/null || true
}

if [ "${1:-}" = "--uninstall" ]; then
  say "Removing Iris (your clips in $OUT are kept)"
  stop_service
  if [ "$goos" = linux ]; then
    systemctl --user disable iris.service 2>/dev/null || true
    rm -f "$UNIT" "$HOME/.config/autostart/iris.desktop"
    systemctl --user daemon-reload 2>/dev/null || true
  else
    rm -f "$PLIST"
  fi
  rm -rf "$APP"
  say "Done."
  exit 0
fi

SERVER_URL="${1:-${IRIS_KEY_SERVER:-}}"
CLIENT_ID="${2:-${IRIS_KEYSERVER_CLIENT_ID:-}}"
CLIENT_SECRET="${3:-${IRIS_KEYSERVER_CLIENT_SECRET:-}}"
case "${CLIENT_ID:+id}/${CLIENT_SECRET:+secret}" in
  id/secret|/) ;;
  *) die "give both the key server client id and secret, or neither" ;;
esac
case "$SERVER_URL" in
  https://*) ;;
  "") die "missing the key server URL. Run: curl -fsSL https://github.com/$REPO/releases/latest/download/install.sh | sh -s -- 'https://...'" ;;
  *) die "the key server URL must start with https://" ;;
esac

command -v curl >/dev/null 2>&1 || die "curl is needed"
command -v gunzip >/dev/null 2>&1 || die "gunzip is needed"

fetch() { # url dest
  curl -fL --retry 3 --progress-bar -o "$2.part" "$1" || die "download failed: $1"
  mv "$2.part" "$2"
}

say "Installing Iris into $APP"
mkdir -p "$BIN" "$APP/in" "$APP/data" "$OUT"
stop_service

say "Downloading iris ($goos/$goarch)"
fetch "$DOWNLOAD/iris-$goos-$goarch" "$BIN/iris"
chmod 755 "$BIN/iris"

# ffmpeg-static's b6.1.1 release ships ffmpeg 6.1.1 on Windows, 7.0.2 on Linux
# and 6.0 on macOS; clipcut needs 6 or newer. A marker records which download
# is installed, so an update doesn't fetch 60 MB again.
for tool in ffmpeg ffprobe; do
  src="$FFMPEG_RELEASE/$tool-$goos-$ffarch.gz"
  if [ -x "$BIN/$tool" ] && [ "$(cat "$BIN/$tool.source" 2>/dev/null)" = "$src" ]; then
    continue
  fi
  say "Downloading $tool"
  fetch "$src" "$BIN/$tool.gz"
  gunzip -f "$BIN/$tool.gz"
  chmod 755 "$BIN/$tool"
  printf '%s\n' "$src" > "$BIN/$tool.source"
done

port_busy() {
  if command -v ss >/dev/null 2>&1; then
    ss -ltn 2>/dev/null | awk '{print $4}' | grep -qE "[:.]$1\$"
  elif command -v lsof >/dev/null 2>&1; then
    lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1
  else
    (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
  fi
}
PORT=""
for p in $PORTS; do
  if ! port_busy "$p"; then PORT=$p; break; fi
done
[ -n "$PORT" ] || die "ports $PORTS are all in use"

json() { # escape a string for JSON
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

LLM_BASE=""
if [ -n "${IRIS_LLM_BASE_URL:-}" ]; then   # testing only: a stand-in for OpenRouter
  LLM_BASE="
    \"base_url\": \"$(json "$IRIS_LLM_BASE_URL")\","
fi

say "Writing the configuration (dashboard on port $PORT)"
umask 077
cat > "$CFG.tmp" <<EOF
{
  "input_root": "$(json "$APP/in")",
  "output_root": "$(json "$OUT")",
  "data_root": "$(json "$APP/data")",
  "listen": "127.0.0.1:$PORT",
  "contact_url": "https://github.com/$REPO",
  "contact_email": "",
  "client_mode": true,
  "keep_unknown_licence_videos": true,
  "keep_unknown_licence_images": true,
  "disabled_sources": [],
  "form": {
    "orientation": "any",
    "video_min_short_side": 720,
    "image_min_short_side": 1280,
    "clip_min": 3,
    "clip_max": 15,
    "video_max_results": 2,
    "image_max_results": 5,
    "clips_per_asset": 1
  },
  "llm": {
    "backend": "openrouter",
    "score_model": "$SCORE_MODEL",
    "steer_model": "$STEER_MODEL",
    "score_effort": "low",
    "steer_effort": "medium",
    "max_tokens": 16000,$LLM_BASE
    "openrouter": {"app_title": "Iris", "referer": "", "data_collection": "deny"}
  },
  "clipcut": {
    "ffmpeg_path": "$(json "$BIN/ffmpeg")",
    "ffprobe_path": "$(json "$BIN/ffprobe")"
  },
  "keys": {
    "server_url": "$(json "$SERVER_URL")",
    "file": "$(json "$APP/keys.json")",
    "cache_fetched": true
  }
}
EOF
mv "$CFG.tmp" "$CFG"
umask 022

say "Checking the configuration"
"$BIN/iris" check -config "$CFG" || die "iris rejected the configuration"

if [ -n "$CLIENT_ID" ]; then
  say "Saving the key server token in the keys file"
  # Through the environment, so the values never show in a process list.
  IRIS_KEYSERVER_CLIENT_ID="$CLIENT_ID" IRIS_KEYSERVER_CLIENT_SECRET="$CLIENT_SECRET" \
    "$BIN/iris" keyserver-token -config "$CFG" >/dev/null || die "could not save the key server token"
fi

say "Starting Iris now and at every login"
if [ "$goos" = linux ] && command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; then
  mkdir -p "$(dirname "$UNIT")"
  cat > "$UNIT" <<EOF
[Unit]
Description=Iris clip finder (dashboard on http://127.0.0.1:$PORT)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart="$BIN/iris" serve -config "$CFG"
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
  systemctl --user daemon-reload
  systemctl --user enable --now iris.service >/dev/null 2>&1
  systemctl --user restart iris.service
  # Linger starts it at boot, before anyone logs in. Not every system allows
  # it; without it, Iris starts when you log in.
  loginctl enable-linger "$(id -un)" >/dev/null 2>&1 || true
elif [ "$goos" = linux ]; then
  mkdir -p "$HOME/.config/autostart"
  cat > "$HOME/.config/autostart/iris.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=Iris
Exec="$BIN/iris" serve -config "$CFG"
X-GNOME-Autostart-enabled=true
NoDisplay=true
EOF
  nohup "$BIN/iris" serve -config "$CFG" >/dev/null 2>&1 &
else
  mkdir -p "$(dirname "$PLIST")"
  cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN/iris</string><string>serve</string><string>-config</string><string>$CFG</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>StandardErrorPath</key><string>$APP/data/launchd.log</string>
</dict>
</plist>
EOF
  launchctl bootstrap "gui/$(id -u)" "$PLIST"
fi

URL="http://127.0.0.1:$PORT"
say "Waiting for the dashboard"
i=0
until curl -fs -o /dev/null "$URL/"; do
  i=$((i + 1))
  [ $i -lt 60 ] || die "the dashboard did not start; its log is in $APP/data/logs/iris.log"
  sleep 1
done

say "Iris is running: $URL   (clips are saved in $OUT)"
if [ -n "${IRIS_NO_BROWSER:-}" ]; then :
elif [ "$goos" = darwin ]; then open "$URL" 2>/dev/null || true
else (xdg-open "$URL" >/dev/null 2>&1 &) || true
fi
