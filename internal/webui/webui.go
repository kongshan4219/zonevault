// Package webui embeds the built React app (web-ui/dist) into the zonevaultd
// binary, per AGENTS.md §1: a single Go executable serves the whole product.
//
// dist/ is checked into the repository like a generated-but-vendored asset:
// go:embed needs the directory to exist at compile time, and AGENTS.md §7's
// "Go 代码" gate (plain `go test ./...`, no npm step) must keep working for
// changes that never touch web-ui. Rebuild it with `npm --prefix web-ui run
// build` and commit the result whenever web-ui/src changes.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the built single-page app. There is no client-side router
// (docs/slices/01-login.md §3 decision 8), so a plain static file server is
// enough: the app never requests a path the build doesn't produce.
func Handler() (http.Handler, error) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, err
	}
	return http.FileServer(http.FS(sub)), nil
}
