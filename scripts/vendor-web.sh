#!/bin/sh
# Refresh the third-party browser modules in web/vendor from npm.
# The web UI has no build step: these files are committed as they are.
set -eu

PREACT=10.29.8
HTM=3.1.1
UPLOT=1.6.32

root=$(cd "$(dirname "$0")/.." && pwd)
out="$root/web/vendor"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

cd "$tmp"
npm pack --silent "preact@$PREACT" "htm@$HTM" "uplot@$UPLOT" >/dev/null
for f in *.tgz; do
	mkdir -p "${f%.tgz}"
	tar -xzf "$f" -C "${f%.tgz}"
done

strip_map() { sed '/^\/\/# sourceMappingURL=/d' "$1"; }

mkdir -p "$out"
strip_map "preact-$PREACT/package/dist/preact.module.js" >"$out/preact.module.js"
# Point the hooks at the vendored copy: browsers cannot resolve "preact".
strip_map "preact-$PREACT/package/hooks/dist/hooks.module.js" |
	sed 's#from"preact"#from"./preact.module.js"#; s#from "preact"#from "./preact.module.js"#' >"$out/hooks.module.js"
strip_map "htm-$HTM/package/dist/htm.module.js" >"$out/htm.module.js"
strip_map "uplot-$UPLOT/package/dist/uPlot.esm.js" >"$out/uPlot.esm.js"
cp "uplot-$UPLOT/package/dist/uPlot.min.css" "$out/uPlot.min.css"

{
	echo "Third-party files in this directory (all MIT licensed):"
	echo "  preact.module.js, hooks.module.js  preact $PREACT"
	echo "  htm.module.js                      htm $HTM"
	echo "  uPlot.esm.js, uPlot.min.css        uplot $UPLOT"
	for p in "preact-$PREACT" "htm-$HTM" "uplot-$UPLOT"; do
		echo
		echo "==== ${p%-*} ===="
		cat "$p/package/LICENSE"* 2>/dev/null || cat "$p/package/license"*
	done
} >"$out/LICENSES.txt"

grep -q 'from"./preact.module.js"' "$out/hooks.module.js" || { echo "hooks import not rewritten" >&2; exit 1; }
echo "web/vendor updated"
