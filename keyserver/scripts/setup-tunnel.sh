#!/usr/bin/env bash
# Creates the Cloudflare Tunnel for the key server and runs it as a user
# service (KEY-SERVER.md section 9). Safe to run again.
#
# Before running it:
#   1. the domain is an active zone in your Cloudflare account;
#   2. `cloudflared tunnel login` was run (writes ~/.cloudflared/cert.pem);
#   3. the key server answers on 127.0.0.1:6969.
#
#   scripts/setup-tunnel.sh anon14none.dpdns.org [keys]
set -euo pipefail
cd "$(dirname "$0")/.."

domain=${1:?usage: setup-tunnel.sh <domain> [subdomain]}
host="${2:-keys}.$domain"
name=clipfinder-keys
cfdir="$HOME/.cloudflared"

[ -f "$cfdir/cert.pem" ] || { echo "No $cfdir/cert.pem: run 'cloudflared tunnel login' and pick $domain first." >&2; exit 1; }
curl -sf --max-time 3 http://127.0.0.1:6969/healthz >/dev/null || { echo "The key server isn't answering on 127.0.0.1:6969 (systemctl --user status keyserver)." >&2; exit 1; }

uuid=$(cloudflared tunnel list --output json --name "$name" | python3 -c 'import json,sys; t=json.load(sys.stdin); print(t[0]["id"] if t else "")')
if [ -z "$uuid" ]; then
  cloudflared tunnel create "$name" >/dev/null
  uuid=$(cloudflared tunnel list --output json --name "$name" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')
  echo "created tunnel $name ($uuid)"
else
  echo "tunnel $name exists ($uuid)"
fi
chmod 600 "$cfdir/$uuid.json" "$cfdir/cert.pem"

cat > "$cfdir/config.yml" <<YAML
tunnel: $uuid
credentials-file: $cfdir/$uuid.json
ingress:
  - hostname: $host
    service: http://127.0.0.1:6969
  - service: http_status:404
YAML
cloudflared tunnel --config "$cfdir/config.yml" ingress validate

cloudflared tunnel route dns --overwrite-dns "$name" "$host"

install -Dm644 cloudflared.service "$HOME/.config/systemd/user/cloudflared-keys.service"
systemctl --user daemon-reload
systemctl --user enable --now cloudflared-keys.service
systemctl --user restart cloudflared-keys.service

echo "waiting for https://$host/healthz ..."
for _ in $(seq 60); do
  if [ "$(curl -s --max-time 5 "https://$host/healthz" || true)" = ok ]; then
    echo "tunnel up: https://$host/healthz answers ok"
    exit 0
  fi
  sleep 5
done
echo "https://$host/healthz did not answer within 5 minutes; check: systemctl --user status cloudflared-keys; cloudflared tunnel info $name" >&2
exit 1
