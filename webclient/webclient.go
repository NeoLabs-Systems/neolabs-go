// Package webclient serves the shared NeoLabs Flutter web SPA under /app/ and
// the static landing site under /, enforcing no-store rules on Flutter
// bootstrap files, signed-in landing redirects, and optional <head> script
// injection (e.g. telemetry or storage notices).
package webclient

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/NeoLabs-Systems/neolabs-go/landing"
)

var defaultNoStoreFiles = map[string]bool{
	"index.html":                true,
	"main.dart.js":              true,
	"flutter_bootstrap.js":      true,
	"flutter_service_worker.js": true,
	"version.json":              true,
}

// Options configures the static SPA + landing handler.
type Options struct {
	// AppDir is the built Flutter web directory (e.g. flutter_app/build/web).
	AppDir string
	// LandingDir is the static landing directory (e.g. landing/).
	LandingDir string
	// SignedIn reports whether a visitor at "/" has an active session and should
	// be redirected to /app/?from=landing (via neolabs-go/landing).
	SignedIn func(*http.Request) bool
	// InjectAppHead returns HTML snippets (e.g. telemetry script) to insert
	// before </head> in /app/index.html.
	InjectAppHead func(*http.Request) string
	// InjectLandingHead returns HTML snippets to insert before </head> in
	// landing HTML pages.
	InjectLandingHead func(*http.Request) string
}

// Handler serves /app/ (Flutter SPA) and / (landing pages). Call Close when
// done to release open directory roots.
type Handler struct {
	opts        Options
	appRoot     *os.Root
	landingRoot *os.Root
}

// New opens AppDir and LandingDir (either may be empty if not present on disk).
func New(opts Options) (*Handler, error) {
	h := &Handler{opts: opts}
	if opts.AppDir != "" {
		if root, err := os.OpenRoot(opts.AppDir); err == nil {
			h.appRoot = root
		}
	}
	if opts.LandingDir != "" {
		if root, err := os.OpenRoot(opts.LandingDir); err == nil {
			h.landingRoot = root
		}
	}
	return h, nil
}

// Close releases directory root handles.
func (h *Handler) Close() error {
	var firstErr error
	if h.appRoot != nil {
		if err := h.appRoot.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if h.landingRoot != nil {
		if err := h.landingRoot.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ServeApp handles /app and /app/* requests with Flutter SPA fallback.
func (h *Handler) ServeApp(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/app" {
		target := "/app/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}
	if h.appRoot == nil {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/app/")), "/")
	if rel == "" || rel == "." {
		h.serveHTML(w, r, h.appRoot, "index.html", h.opts.InjectAppHead)
		return
	}
	if f, info, ok := openRegular(h.appRoot, rel); ok {
		defer f.Close()
		if defaultNoStoreFiles[path.Base(rel)] {
			w.Header().Set("Cache-Control", "no-store, max-age=0")
		}
		if rel == "index.html" {
			h.serveHTML(w, r, h.appRoot, "index.html", h.opts.InjectAppHead)
			return
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	// Missing asset with a file extension returns 404; SPA routes fall back to index.html.
	if strings.Contains(path.Base(rel), ".") {
		http.NotFound(w, r)
		return
	}
	h.serveHTML(w, r, h.appRoot, "index.html", h.opts.InjectAppHead)
}

// ServeLanding handles / and landing asset requests with signed-in redirect.
func (h *Handler) ServeLanding(w http.ResponseWriter, r *http.Request) {
	if h.opts.SignedIn != nil {
		landing.RedirectSignedIn(h.opts.SignedIn, http.HandlerFunc(h.serveLandingStatic)).ServeHTTP(w, r)
		return
	}
	h.serveLandingStatic(w, r)
}

func (h *Handler) serveLandingStatic(w http.ResponseWriter, r *http.Request) {
	if h.landingRoot == nil {
		http.Redirect(w, r, "/app/", http.StatusFound)
		return
	}
	rel := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if rel == "" || rel == "." {
		rel = "index.html"
	}
	if f, info, ok := openRegular(h.landingRoot, rel); ok {
		defer f.Close()
		if strings.HasSuffix(strings.ToLower(rel), ".html") {
			h.serveHTML(w, r, h.landingRoot, rel, h.opts.InjectLandingHead)
			return
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	if _, _, ok := openRegular(h.landingRoot, "404.html"); ok {
		w.WriteHeader(http.StatusNotFound)
		h.serveHTMLStatus(w, r, h.landingRoot, "404.html", h.opts.InjectLandingHead, false)
		return
	}
	http.NotFound(w, r)
}

func (h *Handler) serveHTML(w http.ResponseWriter, r *http.Request, root *os.Root, name string, inject func(*http.Request) string) {
	h.serveHTMLStatus(w, r, root, name, inject, true)
}

func (h *Handler) serveHTMLStatus(w http.ResponseWriter, r *http.Request, root *os.Root, name string, inject func(*http.Request) string, writeOK bool) {
	f, err := root.Open(name)
	if err != nil {
		if writeOK {
			http.NotFound(w, r)
		}
		return
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		if writeOK {
			http.Error(w, "Internal server error", http.StatusInternalServerError)
		}
		return
	}
	if inject != nil {
		if snippet := inject(r); snippet != "" {
			if idx := bytes.Index(bytes.ToLower(data), []byte("</head>")); idx >= 0 {
				var buf bytes.Buffer
				buf.Write(data[:idx])
				buf.WriteString(snippet)
				buf.Write(data[idx:])
				data = buf.Bytes()
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	if writeOK {
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.Write(data)
}

func openRegular(root *os.Root, rel string) (*os.File, fs.FileInfo, bool) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, false
	}
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		_ = f.Close()
		return nil, nil, false
	}
	return f, info, true
}
