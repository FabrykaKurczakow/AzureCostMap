// Package web embeds the built single-page UI for the serve command. `bun run build`
// writes the Vite output to dist/app; the committed dist/.gitkeep keeps a Go-only
// build compiling when the UI has not been built (serve then answers GET / with 503).
package web

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Assets returns the dist/app sub-filesystem: the built SPA (index.html plus
// assets/). It is empty when the UI was not built before go build.
func Assets() (fs.FS, error) {
	sub, err := fs.Sub(dist, "dist/app")
	if err != nil {
		return nil, fmt.Errorf("opening embedded dist/app: %w", err)
	}
	return sub, nil
}
