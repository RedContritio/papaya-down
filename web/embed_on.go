//go:build embedweb

package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedDist embed.FS

func init() {
	sub, err := fs.Sub(embeddedDist, "dist")
	if err == nil {
		distFS = sub
	}
}
