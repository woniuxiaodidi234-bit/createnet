#!/bin/sh
# Cross-compile the release files (docs/06 section 3) into dist/.
#
#   scripts/build-release.sh [version]
#
# The version defaults to `git describe`, or "dev" outside a git checkout.
# OUT=<dir> changes the output directory. Everything is built with
# CGO_ENABLED=0, so one Linux or macOS machine builds every target.
#
# RELEASE_REPO=<owner/name> makes the build a release of that GitHub
# repository (the CI sets it on v* tags): the programs show the release's
# line.sh, and dist/line.sh is written for it (docs/07 section 3). The
# version must then be the release tag.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

version=${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
out=${OUT:-dist}
pkg=github.com/woniuxiaodidi234-bit/nettest
ldflags="-s -w -X $pkg/internal/version.Version=$version"
repo=${RELEASE_REPO:-}
if [ -n "$repo" ]; then
	case $repo in
	*/*) ;;
	*) echo "RELEASE_REPO should be owner/name, not $repo" >&2 && exit 1 ;;
	esac
	case $version in
	*-dirty | dev) echo "a release needs a clean tagged checkout (version $version)" >&2 && exit 1 ;;
	esac
	ldflags="$ldflags -X $pkg/internal/version.Repo=$repo"
fi

# Probe targets; keep in step with hub.ReleaseTargets (internal/hub/install.go).
targets="linux/amd64 linux/arm64 linux/arm linux/386 linux/mipsle
windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 android/arm64"
# modernc.org/sqlite has no linux/mipsle port, so the full program (which
# contains the hub) skips it. Routers on mipsle only need the probe.
full_skip="linux/mipsle"
# Hub tarballs: the full program plus every probe package in dist/.
hub_targets="linux/amd64 linux/arm64"

suffix() { [ "$1" = windows ] && echo .exe || true; }

build() { # build <cmd> <goos> <goarch> <output>
	echo "  $1 $2/$3"
	env CGO_ENABLED=0 GOOS="$2" GOARCH="$3" GOARM=7 GOMIPS=softfloat \
		go build -trimpath -ldflags "$ldflags" -o "$4" "./cmd/$1"
}

mkdir -p "$out"
rm -f "$out"/nettest-* "$out"/SHA256SUMS "$out"/line.sh

echo "nettest $version -> $out/"
for t in $targets; do
	goos=${t%/*} goarch=${t#*/}
	build nettest-probe "$goos" "$goarch" "$out/nettest-probe-$goos-$goarch$(suffix "$goos")"
done
if [ -n "$repo" ]; then
	go run ./scripts/linesh -repo "$repo" -tag "$version" -dist "$out" -o "$out/line.sh"
	echo "  line.sh ($repo $version)"
fi
for t in $targets; do
	case " $full_skip " in *" $t "*) continue ;; esac
	goos=${t%/*} goarch=${t#*/}
	build nettest "$goos" "$goarch" "$out/nettest-$goos-$goarch$(suffix "$goos")"
done

# GNU tar records the builder's uid; make the files root-owned instead.
taropts=
if tar --version 2>/dev/null | grep -q GNU; then
	taropts="--owner=0 --group=0 --numeric-owner"
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for t in $hub_targets; do
	goos=${t%/*} goarch=${t#*/}
	name=nettest-hub-$goos-$goarch
	mkdir -p "$tmp/$name/dist"
	cp "$out/nettest-$goos-$goarch" "$tmp/$name/nettest"
	cp "$out"/nettest-probe-* "$tmp/$name/dist/"
	# shellcheck disable=SC2086
	tar $taropts -C "$tmp" -czf "$out/$name.tar.gz" "$name"
	echo "  $name.tar.gz"
done

(
	cd "$out"
	files=$(ls nettest-* line.sh 2>/dev/null || true)
	# shellcheck disable=SC2086
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum $files >SHA256SUMS
	else
		shasum -a 256 $files >SHA256SUMS
	fi
)
echo "done: $(ls "$out" | wc -l | tr -d ' ') files"
