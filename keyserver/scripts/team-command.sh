#!/bin/sh
# Prints the install commands to send to the team, with the secret key server
# URL filled in. Share them privately: the URL gives every key.
set -eu
u=$(cat "$HOME/.config/clipfinder-keyserver/server-url")
base=https://github.com/shtmthw/Iris/releases/latest/download
printf 'Windows (PowerShell or Win+R):\n  powershell -ExecutionPolicy Bypass -c "& ([scriptblock]::Create((irm %s/install.ps1))) '"'"'%s'"'"'"\n\n' "$base" "$u"
printf 'macOS / Linux (terminal):\n  curl -fsSL %s/install.sh | sh -s -- '"'"'%s'"'"'\n' "$base" "$u"
