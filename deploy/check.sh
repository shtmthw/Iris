#!/bin/sh
# Post-install checks on the VM (HOSTING.md 5.4 step 7).
#
#   deploy/check.sh iris.example.org
#
# Run it on the VM itself. It talks to Iris on 127.0.0.1:8787 with the
# public Host header, the way cloudflared does.
set -u
HOST=${1:?usage: check.sh PUBLIC_HOST}
URL=http://127.0.0.1:8787
fails=0
ok()   { printf 'ok    %s\n' "$*"; }
bad()  { printf 'FAIL  %s\n' "$*"; fails=$((fails + 1)); }

code=$(curl -s -o /dev/null -w '%{http_code}' -H "Host: $HOST" "$URL/")
[ "$code" = 200 ] && ok "GET / with Host: $HOST is 200" || bad "GET / with Host: $HOST is $code, want 200"

code=$(curl -s -o /dev/null -w '%{http_code}' -H "Host: evil.example.com" "$URL/")
[ "$code" = 421 ] && ok "another Host is refused (421)" || bad "another Host got $code, want 421"

code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Host: $HOST" -H 'Content-Type: application/json' -d '{}' "$URL/api/requests")
[ "$code" = 403 ] && ok "POST without Origin is 403" || bad "POST without Origin got $code, want 403"

code=$(curl -s -o /dev/null -w '%{http_code}' -X POST -H "Host: $HOST" -H "Origin: http://$HOST" -H 'Content-Type: application/json' -d '{}' "$URL/api/requests")
[ "$code" = 403 ] && ok "POST with Origin http://$HOST is 403" || bad "POST with an http:// Origin got $code, want 403"

robots=$(curl -s -H "Host: $HOST" "$URL/robots.txt")
printf '%s' "$robots" | grep -q '^Disallow: /$' && printf '%s' "$robots" | grep -q '^User-agent: \*$' \
  && ok "/robots.txt disallows everything" || bad "/robots.txt: $robots"

hdrs=$(curl -s -D - -o /dev/null -H "Host: $HOST" "$URL/")
printf '%s' "$hdrs" | grep -qi '^x-robots-tag: noindex, nofollow, noarchive' && ok "X-Robots-Tag set" || bad "X-Robots-Tag missing"
printf '%s' "$hdrs" | grep -qi '^strict-transport-security: max-age=31536000' && ok "HSTS set" || bad "HSTS missing"

# Nothing but SSH may listen on a non-loopback address.
public=$(ss -Htln | awk '{print $4}' | grep -vE '^(127\.[0-9.]+|\[::1\]|::1)(%[A-Za-z0-9]+)?:[0-9]+$' | grep -vE '[:.]22$' || true)
[ -z "$public" ] && ok "nothing but SSH listens on a public interface" || bad "listening on a public interface: $public"

# What a small VM has to work with, for the log.
free -m | awk '/^Mem:/ {m=$2; a=$7} /^Swap:/ {s=$2} END {printf "ok    memory: %d MB, %d MB available, %d MB swap\n", m, a, s}'

systemctl is-active --quiet iris && ok "iris.service is active" || bad "iris.service is not active"
systemctl is-active --quiet cloudflared && ok "cloudflared is active" || bad "cloudflared is not active"

[ "$fails" = 0 ] && { echo "all checks passed"; exit 0; }
echo "$fails check(s) failed"; exit 1
