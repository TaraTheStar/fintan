// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web carries the built web UI inside the binary, so a box is one
// file and nothing is fetched from anywhere to show a page.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built UI, or false when the binary was built before the
// UI was: the directory then holds only its placeholder.
func Dist() (fs.FS, bool) {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, false
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil, false
	}
	return sub, true
}
