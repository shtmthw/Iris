#!/bin/sh
# Installs or updates Iris on the hosted VM (HOSTING.md 5.4). Runs as root
# with no TTY, so it can be pasted into Azure Run command:
#
#   curl -fsSL https://github.com/shtmthw/Iris/releases/download/TAG/install-vm.sh -o /root/install-vm.sh
#   sh /root/install-vm.sh TAG PUBLIC_HOST
#
# It downloads the release's Linux binary for this VM's CPU (amd64 or
# arm64), the systemd unit, check.sh
# and iris.hosted.example.json, checks each against the release's
# SHA256SUMS, installs the binary to /usr/local/bin/iris, writes
# /etc/iris/iris.json with public_host filled in (only if it doesn't exist),
# installs and enables the unit, restarts Iris and runs check.sh. Re-running
# it with a newer tag updates the binary and keeps the config.
#
# /etc/iris/keyserver.env is written by hand and never created or printed
# here; without it Iris is installed but not started.
set -eu
REPO=shtmthw/Iris
TAG=${1:-}
HOST=${2:-}
die() { echo "install-vm: $*" >&2; exit 1; }
say() { echo "==> $*"; }

echo "$TAG" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || die "usage: install-vm.sh vX.Y.Z PUBLIC_HOST (tag missing or malformed)"
echo "$HOST" | grep -Eiq '^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$' || die "PUBLIC_HOST must be a bare hostname such as iris.example.org"
[ "$(id -u)" = 0 ] || die "run as root"
case "$(uname -m)" in
  x86_64 | amd64) BIN=iris-linux-amd64 ;;
  aarch64 | arm64) BIN=iris-linux-arm64 ;;
  *) die "no Iris build for this CPU ($(uname -m)); releases have amd64 and arm64" ;;
esac
for c in curl sha256sum systemctl ffmpeg ffprobe cloudflared; do
  command -v "$c" >/dev/null 2>&1 || die "$c is missing (cloud-init installs ffmpeg and cloudflared)"
done

say "User and folders"
id iris >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin iris
for d in /srv/iris /srv/iris/input /srv/iris/output /srv/iris/data; do
  [ -d "$d" ] || install -d -o iris -g iris -m 0700 "$d"
done
[ -d /etc/iris ] || install -d -o root -g root -m 0755 /etc/iris

say "Downloading $TAG ($BIN)"
BASE=https://github.com/$REPO/releases/download/$TAG
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for f in SHA256SUMS "$BIN" iris.service check.sh iris.hosted.example.json; do
  curl -fsSL --retry 3 -o "$tmp/$f" "$BASE/$f" || die "download failed: $f (is $TAG published with the deploy files?)"
done
for f in "$BIN" iris.service check.sh iris.hosted.example.json; do
  want=$(awk -v n="$f" '$2 == n || $2 == "./" n {print $1}' "$tmp/SHA256SUMS")
  got=$(sha256sum "$tmp/$f" | awk '{print $1}')
  [ -n "$want" ] && [ "$want" = "$got" ] || die "SHA-256 mismatch for $f"
done
say "SHA-256 verified"

say "Installing"
install -o root -g root -m 0755 "$tmp/$BIN" /usr/local/bin/iris.new
mv -f /usr/local/bin/iris.new /usr/local/bin/iris
install -d -o root -g root -m 0755 /usr/local/lib/iris
install -o root -g root -m 0755 "$tmp/check.sh" /usr/local/lib/iris/check.sh
install -o root -g root -m 0644 "$tmp/iris.hosted.example.json" /usr/local/lib/iris/iris.hosted.example.json
install -o root -g root -m 0644 "$tmp/iris.service" /etc/systemd/system/iris.service

if [ -f /etc/iris/iris.json ]; then
  say "Keeping /etc/iris/iris.json"
  grep -q "\"public_host\": *\"$HOST\"" /etc/iris/iris.json || echo "warning: /etc/iris/iris.json has a different public_host; it was not changed"
else
  say "Writing /etc/iris/iris.json"
  sed -e "s|\"public_host\": \"iris.example.org\"|\"public_host\": \"$HOST\"|" \
      -e 's|"https://example.org/replace-with-a-contact-page"|"https://github.com/shtmthw/Iris"|' \
      -e 's|"replace-me@example.org"|""|' \
      "$tmp/iris.hosted.example.json" > /etc/iris/iris.json.tmp
  grep -q "\"public_host\": \"$HOST\"" /etc/iris/iris.json.tmp || die "could not set public_host in the config"
  chmod 0644 /etc/iris/iris.json.tmp
  mv /etc/iris/iris.json.tmp /etc/iris/iris.json
fi
runuser -u iris -- /usr/local/bin/iris check -config /etc/iris/iris.json >/dev/null || die "iris rejected /etc/iris/iris.json"
say "Config OK"

systemctl daemon-reload
systemctl enable iris.service >/dev/null 2>&1

if [ ! -f /etc/iris/keyserver.env ]; then
  echo "Iris is installed but not started: /etc/iris/keyserver.env is missing."
  echo "Write it (mode 0600, root:iris) with IRIS_KEYSERVER_URL and IRIS_KEYSERVER_TOKEN,"
  echo "then run: systemctl restart iris && /usr/local/lib/iris/check.sh $HOST"
  exit 0
fi
perm=$(stat -c %a /etc/iris/keyserver.env)
[ "$perm" = 600 ] || echo "warning: /etc/iris/keyserver.env is mode $perm; it should be 600"

say "Restarting Iris"
systemctl restart iris.service
i=0
until curl -fs -o /dev/null -H "Host: $HOST" http://127.0.0.1:8787/robots.txt; do
  i=$((i + 1))
  [ $i -lt 60 ] || { journalctl -u iris -n 20 --no-pager | cut -c1-300; die "Iris did not start"; }
  sleep 1
done
say "Iris $TAG is running on 127.0.0.1:8787"
/usr/local/lib/iris/check.sh "$HOST"
