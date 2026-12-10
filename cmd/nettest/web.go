package main

import (
	"io/fs"

	"github.com/woniuxiaodidi234-bit/nettest/web"
)

// webFS returns the embedded web UI.
func webFS() fs.FS { return web.FS() }
