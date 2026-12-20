#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Prints the licence of everything the binary is made of: the Go modules it
# links, Go itself, and the packages the page was built from. They are read
# off the build and not kept as a list, so none is missed when one is added.
# Run after the web UI is built.
set -eu
cd "$(dirname "$0")/.."

[ -s web/packages.txt ] || { echo "build the web UI first: make web" >&2; exit 1; }

# entry NAME DIRECTORY: every licence file of one component. One with none is
# an error, so that it is looked at before anything is handed out.
entry() {
  found=
  for f in "$2"/*; do
    case $(basename "$f" | tr '[:upper:]' '[:lower:]') in
      license* | licence* | copying* | notice* | patents*) ;;
      *) continue ;;
    esac
    [ -f "$f" ] || continue
    printf '\n%s\n%s (%s)\n%s\n\n' "$line" "$1" "$(basename "$f")" "$line"
    cat "$f"
    found=1
  done
  [ -n "$found" ] || { echo "$1 has no licence file" >&2; exit 1; }
}
line=$(printf '%080d' 0 | tr 0 =)

echo "What fintan is built from, and the licence of each part."

# A distribution may keep Go's licence away from its root. The modules the Go
# project publishes beside it carry the same text.
goroot=$(go env GOROOT)
[ -f "$goroot/LICENSE" ] || goroot=$(go list -m -f '{{.Dir}}' golang.org/x/net)
entry "Go $(go env GOVERSION)" "$goroot"
modules=$(go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/fintan | LC_ALL=C sort -u)
echo "$modules" | while read -r path version dir; do entry "$path $version" "$dir"; done
while read -r name; do
  version=$(node -p 'require(process.argv[1]).version' "./web/node_modules/$name/package.json")
  entry "$name $version" "web/node_modules/$name"
done < web/packages.txt
