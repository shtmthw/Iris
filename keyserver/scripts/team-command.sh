#!/bin/sh
# Prints the install commands to send to the team, with the secret key server
# URL filled in. Share them privately: the URL gives every key.
#
# When ~/.config/iris-keyserver/token.env holds KEYSERVER_TOKEN (the key
# server's bearer token, HOSTING.md 2.8), the commands carry it too, and the
# installer saves it in the keys file.
set -eu
dir="$HOME/.config/iris-keyserver"
u=$(cat "$dir/server-url")
tok=""
if [ -f "$dir/token.env" ]; then
  t=$(sed -n 's/^KEYSERVER_TOKEN=//p' "$dir/token.env" | tr -d '"'"'"' \r')
  [ -n "$t" ] && tok=" '$t'"
fi
base=https://github.com/shtmthw/Iris/releases/latest/download
printf 'Windows (PowerShell or Win+R):\n  powershell -ExecutionPolicy Bypass -c "& ([scriptblock]::Create((irm %s/install.ps1))) '"'"'%s'"'"'%s"\n\n' "$base" "$u" "$tok"
printf 'macOS / Linux (terminal):\n  curl -fsSL %s/install.sh | sh -s -- '"'"'%s'"'"'%s\n' "$base" "$u" "$tok"
