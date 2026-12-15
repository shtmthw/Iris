#!/bin/sh
# Prints the install commands to send to the team, with the secret key server
# URL filled in. Share them privately: the URL gives every key.
#
# When ~/.config/iris-keyserver/access-token exists (two lines: the
# Cloudflare Access service token's client id, then its secret; HOSTING.md
# 2.8), the commands carry it too, and the installer saves it in the keys file.
set -eu
dir="$HOME/.config/iris-keyserver"
u=$(cat "$dir/server-url")
tok=""
if [ -f "$dir/access-token" ]; then
  id=$(sed -n 1p "$dir/access-token") secret=$(sed -n 2p "$dir/access-token")
  [ -n "$id" ] && [ -n "$secret" ] || { echo "access-token must hold the client id and the secret on two lines" >&2; exit 1; }
  tok=" '$id' '$secret'"
fi
base=https://github.com/shtmthw/Iris/releases/latest/download
printf 'Windows (PowerShell or Win+R):\n  powershell -ExecutionPolicy Bypass -c "& ([scriptblock]::Create((irm %s/install.ps1))) '"'"'%s'"'"'%s"\n\n' "$base" "$u" "$tok"
printf 'macOS / Linux (terminal):\n  curl -fsSL %s/install.sh | sh -s -- '"'"'%s'"'"'%s\n' "$base" "$u" "$tok"
