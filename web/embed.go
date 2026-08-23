// Package web carries the built frontend into the binary.
//
// The dist directory is produced by `npm run build` in this directory. A
// placeholder index.html is committed so that `go build` works on a fresh
// checkout before anyone has installed Node; the real build overwrites it.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built SPA rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// Only reachable if the embed directive itself is wrong, which is a
		// compile-time-adjacent bug rather than a runtime condition.
		panic(err)
	}
	return sub
}
