#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Builds one release archive into dist/: what a tag publishes, and what
# scripts/verify.sh builds again to compare with one. Nothing in the archive
# comes from the machine, so one commit, one Go and one Node give the same
# file. Run after the web UI is built: make web.
#
#   scripts/package.sh VERSION GOOS GOARCH
#
# SOURCE is where the page tells its people the source is; whoever publishes
# a changed fintan sets it to their own.
set -eu
cd "$(dirname "$0")/.."

[ $# -eq 3 ] || { echo "usage: $0 VERSION GOOS GOARCH" >&2; exit 1; }
version=$1
name="fintan_${version}_$2_$3"
source=${SOURCE:-https://github.com/TaraTheStar/fintan/tree/${version}}

# Go's defaults, whatever 'go env -w' has set on this machine.
export GOOS="$2" GOARCH="$3" GOAMD64=v1 GOARM64=v8.0 CGO_ENABLED=0 GOFLAGS='' GOEXPERIMENT=''

[ -z "$(git status --porcelain)" ] ||
  echo "warning: the tree has changes; the binary records that, and no one can build it again" >&2

rm -rf "dist/${name}" "dist/${name}.tar.gz"
mkdir -p "dist/${name}"
go build -trimpath -ldflags "-s -w -X main.version=${version} -X main.source=${source}" -o "dist/${name}/fintan" ./cmd/fintan
./scripts/third-party.sh > "dist/${name}/THIRD-PARTY.txt"
cp LICENSE NOTICE README.md fintan.example.toml "dist/${name}/"

# Left to itself, tar records when the build ran, who ran it, their umask, and
# the order this filesystem lists a directory in; gzip records the time. Each
# is replaced by something the commit decides.
cd dist
tar --sort=name --format=gnu --mtime="@$(git log -1 --format=%ct)" \
  --owner=0 --group=0 --numeric-owner --mode=go-w,a+rX \
  -cf - "${name}" | gzip -n > "${name}.tar.gz"
echo "dist/${name}.tar.gz"
