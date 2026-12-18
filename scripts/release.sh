#!/usr/bin/env bash
# Builds Iris for every platform and publishes a GitHub release with the
# two installers. Teammates' install command always fetches the latest one.
#
#   scripts/release.sh v0.2.0 "What changed"
set -euo pipefail
cd "$(dirname "$0")/.."

tag=${1:?usage: release.sh vX.Y.Z [notes]}
notes=${2:-"Iris $tag"}
[ -z "$(git status --porcelain --untracked-files=no)" ] || { echo "commit your changes first" >&2; exit 1; }

# The dashboard (iris/web) is built into iris/internal/web/ui/dist, which the
# Go binary embeds. The build is committed so `go build` needs no Node; here
# it is rebuilt from the lockfile and must match what is committed.
command -v npm >/dev/null || { echo "npm is missing: Node 20 or newer builds the dashboard" >&2; exit 1; }
(cd iris/web && npm ci --no-audit --no-fund && npm run build)
if [ -n "$(git status --porcelain -- iris/internal/web/ui/dist)" ]; then
  echo "the dashboard build differs from iris/internal/web/ui/dist: commit the rebuilt files first" >&2
  exit 1
fi

dist=$(mktemp -d)
trap 'rm -rf "$dist"' EXIT
cd iris
for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  os=${t%/*} arch=${t#*/} ext= ldflags="-s -w"
  if [ "$os" = windows ]; then ext=.exe; ldflags="$ldflags -H=windowsgui"; fi  # no console window
  echo "building $os/$arch"
  # Memory cap: the Anthropic SDK build can exhaust RAM on this machine.
  systemd-run --user --scope --quiet -p MemoryMax=3G -p MemorySwapMax=0 \
    env CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" GOMEMLIMIT=2GiB GOMAXPROCS=2 GOFLAGS="-p=1 -gcflags=all=-c=1" \
    go build -trimpath -ldflags "$ldflags" -o "$dist/iris-$os-$arch$ext" ./cmd/iris
done
cd ..
cp install/install.sh install/install.ps1 "$dist/"
# The hosted VM's installer fetches these from the release (HOSTING.md 5.4).
cp deploy/install-vm.sh deploy/check.sh deploy/iris.service iris/iris.hosted.example.json "$dist/"
(cd "$dist" && sha256sum ./* > SHA256SUMS)

git push origin HEAD
gh release create "$tag" --title "Iris $tag" --notes "$notes" "$dist"/*
echo "released $tag: https://github.com/shtmthw/Iris/releases/tag/$tag"
