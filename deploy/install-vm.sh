#!/bin/sh
# Installs or updates Iris on the hosted VM (HOSTING.md 5.4), Ubuntu 24.04.
# Run as root on the VM:
#
#   sudo deploy/install-vm.sh            # first install, or update to the newest release
#   sudo deploy/install-vm.sh v0.6.0     # a given release
#
# It never builds Iris: it downloads the release binary, checks its SHA-256
# against the release's SHA256SUMS, and installs it. The first run also
# creates the iris user, /srv/iris, /etc/iris and the systemd unit; it
# leaves /etc/iris/iris.json and /etc/iris/keyserver.env for you to fill in
# (from iris.hosted.example.json) and doesn't start Iris until they exist.
# cloudflared is installed from Cloudflare's apt repository; its tunnel is
# set up by hand once (deploy/README.md).
set -eu
REPO=shtmthw/Iris
TAG=${1:-latest}
if [ "$TAG" = latest ]; then BASE=https://github.com/$REPO/releases/latest/download
else BASE=https://github.com/$REPO/releases/download/$TAG; fi
HERE=$(cd "$(dirname "$0")" && pwd)

say() { printf '==> %s\n' "$*"; }
[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }

say "Packages: ffmpeg, curl, cloudflared"
if ! command -v cloudflared >/dev/null 2>&1; then
  mkdir -p --mode=0755 /usr/share/keyrings
  curl -fsSL https://pkg.cloudflare.com/cloudflare-main.gpg -o /usr/share/keyrings/cloudflare-main.gpg
  echo "deb [signed-by=/usr/share/keyrings/cloudflare-main.gpg] https://pkg.cloudflare.com/cloudflared any main" \
    > /etc/apt/sources.list.d/cloudflared.list
fi
apt-get update -q
DEBIAN_FRONTEND=noninteractive apt-get install -yq ffmpeg curl cloudflared

say "User iris and folders"
id iris >/dev/null 2>&1 || useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin iris
install -d -o iris -g iris -m 0700 /srv/iris /srv/iris/input /srv/iris/output /srv/iris/data /srv/iris/keys
install -d -o root -g root -m 0755 /etc/iris

say "Iris release binary ($TAG)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/iris-linux-amd64" "$BASE/iris-linux-amd64"
curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$BASE/SHA256SUMS"
want=$(awk '$2 == "./iris-linux-amd64" || $2 == "iris-linux-amd64" {print $1}' "$tmp/SHA256SUMS")
got=$(sha256sum "$tmp/iris-linux-amd64" | awk '{print $1}')
[ -n "$want" ] && [ "$want" = "$got" ] || { echo "SHA-256 mismatch: release says $want, file is $got" >&2; exit 1; }
install -o root -g root -m 0755 "$tmp/iris-linux-amd64" /usr/local/bin/iris.new
mv /usr/local/bin/iris.new /usr/local/bin/iris

say "systemd unit"
install -o root -g root -m 0644 "$HERE/iris.service" /etc/systemd/system/iris.service
systemctl daemon-reload
systemctl enable iris.service >/dev/null

if [ ! -f /etc/iris/iris.json ] || [ ! -f /etc/iris/keyserver.env ]; then
  cat <<MSG
Now create, then run this script again:
  /etc/iris/iris.json       from iris/iris.hosted.example.json (public_host, contact details,
                            keys.server_url); mode 0644
  /etc/iris/keyserver.env   two lines, mode 0600, owner root:
                              IRIS_KEYSERVER_CLIENT_ID=...
                              IRIS_KEYSERVER_CLIENT_SECRET=...
MSG
  exit 0
fi
chmod 0600 /etc/iris/keyserver.env
chown root:root /etc/iris/keyserver.env
runuser -u iris -- /usr/local/bin/iris check -config /etc/iris/iris.json

say "Starting Iris"
systemctl restart iris.service
i=0
until curl -fs -o /dev/null -H "Host: $(sed -n 's/.*"public_host": *"\([^"]*\)".*/\1/p' /etc/iris/iris.json)" http://127.0.0.1:8787/; do
  i=$((i + 1)); [ $i -lt 60 ] || { echo "Iris did not start; see journalctl -u iris" >&2; exit 1; }
  sleep 1
done
say "Iris is running on 127.0.0.1:8787. Now run deploy/check.sh <public host>."
