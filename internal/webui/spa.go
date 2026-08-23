// Package webui serves the embedded single-page app.
package webui

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Handler serves static assets from fsys and falls back to index.html for any
// path that is not a file, which is what makes client-side routing work on a
// hard refresh of /apps/foo.
//
// Hashed asset filenames (Vite's default) get a long immutable cache; index.html
// never does, because it is the file that names the current hashes.
func Handler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))

	index, indexErr := fs.ReadFile(fsys, "index.html")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		upath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")

		// index.html is written directly rather than handed to the FileServer,
		// which redirects any request ending in "index.html" back to the
		// directory — turning a plain GET / into a 301 loop through the router.
		if upath == "" || upath == "index.html" {
			serveIndex(w, index, indexErr)
			return
		}

		if info, err := fs.Stat(fsys, upath); err == nil && !info.IsDir() {
			if strings.HasPrefix(upath, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/" + upath
			fileServer.ServeHTTP(w, r2)
			return
		}

		// Unknown API paths must 404 rather than silently returning the SPA
		// shell; a fetch that gets HTML where it expected JSON produces a
		// confusing parse error instead of a clear 404.
		if strings.HasPrefix(upath, "api/") {
			http.NotFound(w, r)
			return
		}

		serveIndex(w, index, indexErr)
	})
}

func serveIndex(w http.ResponseWriter, index []byte, indexErr error) {
	if indexErr != nil {
		http.Error(w, "前端资源未构建。请先运行 `make web`（或 npm --prefix web run build）后重新编译。",
			http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(index)
}
