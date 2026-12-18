#!/bin/sh
# fetch-core.sh <mihomo-version> <goarch> <output.gz>
#
# Produces a gzipped mihomo core for embedding into a bundled onehop build.
#
# Two details matter here:
#
#  1. The source comes from the Go module cache, not a GitHub release asset.
#     That works wherever the module proxy is reachable and pins the exact
#     version through the checksum database.
#  2. It is built as a *main module*, never with "go install pkg@version".
#     mihomo's go.mod carries a replace directive, which module-aware installs
#     reject; a replace is only legal when the module is the main one.
set -eu

version="${1:?usage: fetch-core.sh <version> <arch> <output.gz>}"
arch="${2:?usage: fetch-core.sh <version> <arch> <output.gz>}"
output="${3:?usage: fetch-core.sh <version> <arch> <output.gz>}"

# The build runs inside a throwaway module and a throwaway directory, so resolve
# the output against the caller's directory now; a relative path would land in
# the temp dir and be deleted by the trap.
mkdir -p "$(dirname "$output")"
output="$(cd "$(dirname "$output")" && pwd)/$(basename "$output")"

if [ -f "$output" ]; then
    echo "core already present: $output"
    exit 0
fi

workdir="$(mktemp -d)"
trap 'rm -rf "$workdir"' EXIT

module="github.com/metacubex/mihomo"
echo "resolving $module@$version from the module proxy"

# A throwaway module gives "go mod download" a module context to work in.
cd "$workdir"
go mod init onehop-core-fetch >/dev/null 2>&1

info="$(go mod download -json "$module@$version")"
moddir="$(printf '%s' "$info" | tr ',' '\n' | sed -n 's/.*"Dir": *"\([^"]*\)".*/\1/p' | head -1)"
if [ -z "$moddir" ] || [ ! -f "$moddir/go.mod" ]; then
    echo "failed to resolve $module@$version (no module proxy access?)" >&2
    exit 1
fi

# The module cache is read-only; build from an owned copy.
mkdir -p src
cp -R "$moddir/." src/
chmod -R u+w src

echo "building mihomo $version for linux/$arch"
cd src
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w" -o "$workdir/mihomo" .

mkdir -p "$(dirname "$output")"
gzip -9 -c "$workdir/mihomo" > "$output.tmp"
mv "$output.tmp" "$output"
echo "wrote $output ($(wc -c < "$output") bytes)"
