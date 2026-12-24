#!/bin/bash
# Builds the files of a release: the archives, checksums.txt and version.txt.
#
#   scripts/build-release.sh <version> [<folder>]
#
# The folder, dist without one, gets pr-review_<os>_<arch>.tar.gz for macOS and
# Linux on amd64 and arm64, each holding the binary, the licence and the README.
# version.txt holds <version>, for pr-review update to find the latest one.
# <version> is what pr-review version prints: the tag, such as v1.2.3.
set -euo pipefail

version=${1:-}
case $version in
  "" | *[!A-Za-z0-9.+-]*)
    echo "usage: $0 <version> [<folder>]" >&2
    exit 1
    ;;
esac
out=${2:-dist}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$(dirname "${BASH_SOURCE[0]}")/.."

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

archives=()
for platform in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64; do
  os=${platform%/*} arch=${platform#*/}
  name=pr-review_${os}_${arch}
  mkdir "$tmp/$name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$tmp/$name/pr-review" ./cmd/pr-review
  cp LICENSE README.md "$tmp/$name/"
  # COPYFILE_DISABLE: no ._ files when built on macOS.
  COPYFILE_DISABLE=1 tar -czf "$out/$name.tar.gz" -C "$tmp/$name" pr-review LICENSE README.md
  archives+=("$name.tar.gz")
done

cd "$out"
if command -v sha256sum >/dev/null; then
  sha256sum "${archives[@]}" >checksums.txt
else
  shasum -a 256 "${archives[@]}" >checksums.txt
fi
echo "$version" >version.txt
cat checksums.txt
