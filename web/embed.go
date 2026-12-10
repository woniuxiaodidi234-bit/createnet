// Package web holds the browser UI that the hub serves (docs/05). The
// files are plain ES modules with vendored Preact, htm and uPlot, so there
// is no build step: edit them and rebuild the Go program.
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js style.css manifest.json icon.svg icon-180.png icon-192.png icon-512.png lib pages vendor
var files embed.FS

// FS returns the UI files; index.html is at the root.
func FS() fs.FS { return files }
