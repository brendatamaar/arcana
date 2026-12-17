#!/bin/sh
# Upgrade test: a released version, then this tree, on the same data_dir with real Docker and runsc.
# Usage: scripts/upgrade-test.sh [version]   (default: the latest release tag)
set -eu
cd "$(dirname "$0")/.."

version=${1:-$(git tag --list 'v*' --sort=-v:refname | head -n 1)}
version=${version#v}
[ -n "$version" ] || { echo "no release tag found; name a version" >&2; exit 1; }
case $(uname -m) in
x86_64) arch=amd64 ;;
aarch64) arch=arm64 ;;
*) echo "unsupported machine: $(uname -m)" >&2; exit 1 ;;
esac

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
archive="arcana_${version}_linux_${arch}.tar.gz"
url="https://github.com/brendatamaar/arcana/releases/download/v${version}"
curl -fsSL -o "$dir/$archive" "$url/$archive"
curl -fsSL -o "$dir/checksums.txt" "$url/checksums.txt"
(cd "$dir" && grep " $archive\$" checksums.txt | sha256sum -c -)
mkdir "$dir/release"
tar -xzf "$dir/$archive" -C "$dir/release" arcana
"$dir/release/arcana" version

image="ghcr.io/brendatamaar/arcana:${version}"
docker pull -q "$image"
make templates proxy-image
ARCANA_OLD_BINARY="$dir/release/arcana" ARCANA_OLD_PROXY_IMAGE="$image" \
	go test -tags=integration,upgrade -count=1 -timeout 50m -run '^TestUpgrade$' -v ./test/integration
