package webui

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// FS embeds the built Web UI assets.
//
//go:embed all:dist
var FS embed.FS

// Handler serves the embedded Web UI assets with SPA fallback.
func Handler() http.Handler {
	dist, err := fs.Sub(FS, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			serveNotBuilt(w)
		})
	}

	return newHandler(dist)
}

func newHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)

			return
		}

		if _, err := fs.Stat(fsys, "index.html"); err != nil {
			serveNotBuilt(w)

			return
		}

		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if filePath, ok := lookupRegularFile(fsys, name); ok {
			http.ServeFileFS(w, r, fsys, filePath)

			return
		}

		http.ServeFileFS(w, r, fsys, "index.html")
	})
}

func lookupRegularFile(fsys fs.FS, name string) (string, bool) {
	if name == "" || name == "." || !fs.ValidPath(name) {
		return "", false
	}

	var found string
	err := fs.WalkDir(fsys, ".", func(entryPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entryPath == name {
			found = entryPath

			return fs.SkipAll
		}

		return nil
	})
	if err != nil {
		return "", false
	}

	return found, found != ""
}

func serveNotBuilt(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, "web UI is not built")
}
