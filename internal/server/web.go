package server

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed web/index.html web/style.css web/app.js
var webFS embed.FS

// webHandler serves the embedded web UI at "/".
// It is only mounted when server.enable_web or --web is set.
// The embedded files live under web/ in the source tree and are
// served as "/" -> index.html, "/style.css", "/app.js".
func webHandler() http.Handler {
	// Strip the web/ prefix so /style.css maps to web/style.css
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	// Serve with proper MIME types; FileServerFS handles Content-Type via extension.
	h := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// For SPA-like behaviour: "/" and "/index.html" both serve index.html;
		// unknown paths fallback to index.html so refresh works.
		// But we must not shadow /api/* or /health which are registered before this handler.
		// Since we mount this as "GET /" on ServeMux, Go's pattern matching will ensure
		// more specific "/api/" routes win. For anything else starting with "/" we serve.
		// If path is "/" or "/index.html", serve file; else if file not found, serve index.html.

		// Let FileServer try first; if 404, serve index.html.
		// We cannot easily detect 404 from FileServer, so we use a custom approach:
		// Check if requested file exists in embedded FS; if not, serve index.html.
		path := r.URL.Path
		if path == "/" {
			path = "/index.html"
		}
		// Clean leading "/"
		clean := path
		if len(clean) > 0 && clean[0] == '/' {
			clean = clean[1:]
		}
		if clean == "" {
			clean = "index.html"
		}
		// Try to open file
		if _, err := fs.Stat(sub, clean); err != nil {
			// fallback to index.html for any non-file route (e.g. /episodes/xxx)
			// but keep assets 404 as index.html is okay for this simple UI
			// We serve index.html directly to avoid redirect loops.
			http.ServeFileFS(w, r, sub, "index.html")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// webEnabled returns whether the embedded UI should be served.
// Priority: explicit flag > config value. StaticDir is handled separately.
func (s *Server) webEnabled() bool {
	return s.enableWeb
}
