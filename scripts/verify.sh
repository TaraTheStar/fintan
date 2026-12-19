#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Builds a published release again from its source and checks that the result
# is the same file, byte for byte. The commit and the Go it was built with are
# read out of the published binary; the Node is the one web/.node-version
# names at that commit.
#
#   scripts/verify.sh fintan_v1.2.3_linux_amd64.tar.gz
#
# Needs git, Go 1.21 or later (which fetches the Go the release was built
# with), Node and npm, and network access for Go, the modules and the npm
# packages. A release from a fork is checked with SOURCE set as it published.
set -eu

[ $# -eq 1 ] || { echo "usage: $0 ARCHIVE" >&2; exit 1; }
archive=$(realpath "$1")
repo=$(cd "$(dirname "$0")/.." && pwd)
base=$(basename "$archive" .tar.gz)
rest=${base#fintan_}
goarch=${rest##*_}
rest=${rest%_*}
goos=${rest##*_}
version=${rest%_*}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mkdir "$work/published"
tar -xzf "$archive" -C "$work/published"
bin="$work/published/$base/fintan"
toolchain=$(go version "$bin" | awk '{print $2}')
revision=$(go version -m "$bin" | awk '$2 ~ /^vcs\.revision=/ { sub(/^vcs\.revision=/, "", $2); print $2 }')
[ -n "$revision" ] || { echo "$bin records no commit to build from" >&2; exit 1; }
echo "fintan $version $goos/$goarch: commit $revision, $toolchain"

git clone --quiet --no-checkout "$repo" "$work/src"
git -C "$work/src" checkout --quiet "$revision"

# The page is built by Node, which the binary does not record. A different
# one may build the same page, but is the first suspect when it does not.
want="v$(cat "$work/src/web/.node-version")"
have=$(node --version)
[ "$have" = "$want" ] || echo "warning: the release's page was built with Node $want, this is $have" >&2

(cd "$work/src" && make web && GOTOOLCHAIN=$toolchain ./scripts/package.sh "$version" "$goos" "$goarch") >/dev/null

rebuilt="$work/src/dist/$base.tar.gz"
if cmp -s "$archive" "$rebuilt"; then
  echo "same: $(sha256sum "$archive" | cut -d' ' -f1)"
  exit 0
fi

echo "DIFFERENT: the rebuilt archive is not the published one." >&2
mkdir "$work/rebuilt"
tar -xzf "$rebuilt" -C "$work/rebuilt"
diff -rq "$work/published" "$work/rebuilt" >&2 || true
exit 1
