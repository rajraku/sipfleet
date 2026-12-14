// Package web embeds the built React app (web/dist) into the Go binary,
// so a release is one file and production needs no Node.
//
// Run "make web" (or "npm run build" in this folder) before "go build" to
// include the UI. Without it, the binary still builds and serves the API.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built frontend files, rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded at build time, so this can't fail
	}
	return sub
}
