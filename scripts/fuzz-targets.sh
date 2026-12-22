#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Lists every fuzz target as "package target", one a line. The nightly
# workflow and 'make fuzz' both read it, so a new target is run without
# being added to a list anywhere.
set -eu
cd "$(dirname "$0")/.."
grep -rHo --include='*_test.go' '^func Fuzz[A-Za-z0-9_]*' cmd internal | sort |
while IFS=: read -r file fn; do
	printf './%s %s\n' "$(dirname "$file")" "${fn#func }"
done
