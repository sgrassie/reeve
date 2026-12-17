package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// FS returns the compiled Vue 3 SPA bundle rooted at web/dist.
func FS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}
