// Package flutterweb serves built Flutter web applications (JS and Wasm) with
// content-hashed immutable caching, precompressed Brotli/gzip sidecars,
// explicit Wasm/ES-module MIME types, optional cross-origin isolation headers
// for multithreaded skwasm, and SPA fallback confined to os.Root.
package flutterweb

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"
)

// CrossOriginIsolation selects the COOP/COEP headers emitted on Flutter web
// responses. Multithreaded skwasm requires window.crossOriginIsolated == true,
// which is enabled by Credentialless (Chromium/Firefox) or RequireCorp (all
// browsers including Safari).
type CrossOriginIsolation int

const (
	// IsolationOff emits no COOP/COEP headers. dart2wasm still runs in
	// single-threaded mode and OAuth popups / cross-origin iframes keep working.
	IsolationOff CrossOriginIsolation = iota
	// IsolationCredentialless sets COOP: same-origin and COEP: credentialless.
	IsolationCredentialless
	// IsolationRequireCorp sets COOP: same-origin and COEP: require-corp.
	IsolationRequireCorp
)

// Options configures a Flutter web handler.
type Options struct {
	// Dir returns the built Flutter web directory (e.g. flutter_app/build/web).
	// Called per request so runtime reloads or rebuilds take effect immediately.
	Dir func() string
	// Prefix is the URL mount prefix stripped before resolving files. Defaults
	// to "/app".
	Prefix string
	// BaseHref is substituted for `<base href="/">` in index.html when non-empty.
	// Defaults to "/app/".
	BaseHref string
	// InjectHead returns an optional HTML snippet inserted before </head> in
	// index.html.
	InjectHead func(*http.Request) string
	// TransformHTML optionally transforms the rendered index.html string after
	// BaseHref rewriting and InjectHead (e.g. telemetry script injection).
	TransformHTML func(*http.Request, string) string
	// CrossOriginIsolation controls COOP/COEP headers on served responses.
	CrossOriginIsolation CrossOriginIsolation
	// NoStore lists extra relative paths that must always revalidate.
	NoStore []string
	// MissingHandler is invoked when index.html is not present in Dir. If nil,
	// a 503 Service Unavailable response is returned.
	MissingHandler http.Handler
	// NotFoundHandler is invoked for missing assets (paths with file extensions)
	// or hidden files. If nil, http.NotFound is used.
	NotFoundHandler http.Handler
}

var alwaysRevalidate = map[string]bool{
	"index.html":                true,
	"flutter_bootstrap.js":      true,
	"flutter_service_worker.js": true,
	"version.json":              true,
	"precache_manifest.json":    true,
}

var explicitMIME = map[string]string{
	".wasm":    "application/wasm",
	".mjs":     "text/javascript; charset=utf-8",
	".js":      "text/javascript; charset=utf-8",
	".json":    "application/json; charset=utf-8",
	".map":     "application/json; charset=utf-8",
	".css":     "text/css; charset=utf-8",
	".html":    "text/html; charset=utf-8",
	".svg":     "image/svg+xml",
	".symbols": "application/octet-stream",
}

// Handler serves a Flutter web application under Options.Prefix.
type Handler struct {
	opts      Options
	extraNoSt map[string]bool
	mu        sync.RWMutex
	manifest  manifestCache
}

type manifestCache struct {
	dir     string
	modTime time.Time
	size    int64
	hashed  map[string]bool
}

// New constructs a Handler for the given options.
func New(opts Options) *Handler {
	if opts.Prefix == "" {
		opts.Prefix = "/app"
	}
	opts.Prefix = "/" + strings.Trim(opts.Prefix, "/")
	if opts.BaseHref == "" {
		opts.BaseHref = opts.Prefix + "/"
	}
	extra := make(map[string]bool, len(opts.NoStore))
	for _, p := range opts.NoStore {
		extra[strings.TrimPrefix(path.Clean("/"+p), "/")] = true
	}
	return &Handler{
		opts:      opts,
		extraNoSt: extra,
	}
}

// ServeHTTP serves Flutter web assets and SPA fallback routes.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == h.opts.Prefix {
		target := h.opts.Prefix + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	dir := ""
	if h.opts.Dir != nil {
		dir = h.opts.Dir()
	}
	if dir == "" {
		h.serveMissing(w, r)
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		h.serveMissing(w, r)
		return
	}
	defer root.Close()

	trimmed := strings.TrimPrefix(r.URL.Path, h.opts.Prefix)
	rel := strings.TrimPrefix(path.Clean("/"+trimmed), "/")

	if rel != "" && rel != "." && rel != "index.html" {
		if isHiddenPath(rel) {
			h.serveNotFound(w, r)
			return
		}
		if h.serveAsset(w, r, root, dir, rel, false) {
			return
		}
		// --web-content-hash renames files that hand-written HTML and
		// plugin runtimes still request by their plain names. The plain URL
		// outlives a build, so it must be revalidated, never cached forever.
		if hashed := h.hashedVariant(root, dir, rel); hashed != "" &&
			h.serveAsset(w, r, root, dir, hashed, true) {
			return
		}
		// A missing path with a file extension is a missing asset, never an SPA route.
		if ext := path.Ext(path.Base(rel)); ext != "" && !strings.EqualFold(ext, ".html") {
			h.serveNotFound(w, r)
			return
		}
	}

	h.serveIndex(w, r, root)
}

func (h *Handler) serveNotFound(w http.ResponseWriter, r *http.Request) {
	if h.opts.NotFoundHandler != nil {
		h.opts.NotFoundHandler.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func (h *Handler) serveMissing(w http.ResponseWriter, r *http.Request) {
	if h.opts.MissingHandler != nil {
		h.opts.MissingHandler.ServeHTTP(w, r)
		return
	}
	http.Error(w, "Flutter web build not found.", http.StatusServiceUnavailable)
}

func (h *Handler) applyIsolationHeaders(header http.Header) {
	switch h.opts.CrossOriginIsolation {
	case IsolationCredentialless:
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Embedder-Policy", "credentialless")
	case IsolationRequireCorp:
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Embedder-Policy", "require-corp")
	}
}

func (h *Handler) serveAsset(w http.ResponseWriter, r *http.Request, root *os.Root, dir, rel string, revalidate bool) bool {
	f, info, ok := openRegular(root, rel)
	if !ok {
		return false
	}
	defer f.Close()

	hashed := h.isContentHashed(root, dir, rel)
	if revalidate || alwaysRevalidate[path.Base(rel)] || h.extraNoSt[rel] {
		hashed = false
	}

	header := w.Header()
	h.applyIsolationHeaders(header)
	if ct := contentTypeFor(rel); ct != "" {
		header.Set("Content-Type", ct)
	}
	if hashed {
		header.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		header.Set("Cache-Control", "no-cache")
	}

	// Serve precompressed sidecar (.br preferred over .gz) when the client
	// accepts it and is not requesting a byte range.
	if r.Header.Get("Range") == "" {
		if enc, sf, sinfo, ok := openPrecompressed(root, rel, r.Header.Get("Accept-Encoding")); ok {
			defer sf.Close()
			header.Set("Content-Encoding", enc)
			header.Add("Vary", "Accept-Encoding")
			header.Set("ETag", fmt.Sprintf(`W/"%x-%x-%s"`, sinfo.Size(), sinfo.ModTime().UnixMilli(), enc))
			http.ServeContent(w, r, path.Base(rel), sinfo.ModTime(), sf)
			return true
		}
	}

	header.Add("Vary", "Accept-Encoding")
	header.Set("ETag", fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixMilli()))
	http.ServeContent(w, r, path.Base(rel), info.ModTime(), f)
	return true
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request, root *os.Root) {
	f, info, ok := openRegular(root, "index.html")
	if !ok {
		h.serveMissing(w, r)
		return
	}
	defer f.Close()

	raw, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	page := string(raw)
	if h.opts.BaseHref != "" {
		page = strings.Replace(page, `<base href="/">`, `<base href="`+h.opts.BaseHref+`">`, 1)
	}
	if h.opts.InjectHead != nil {
		if snippet := h.opts.InjectHead(r); snippet != "" {
			if idx := bytes.Index(bytes.ToLower([]byte(page)), []byte("</head>")); idx >= 0 {
				page = page[:idx] + snippet + page[idx:]
			}
		}
	}
	if h.opts.TransformHTML != nil {
		page = h.opts.TransformHTML(r, page)
	}

	header := w.Header()
	h.applyIsolationHeaders(header)
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Cache-Control", "no-cache")
	header.Set("ETag", fmt.Sprintf(`W/"%x-%x"`, len(page), info.ModTime().UnixMilli()))
	http.ServeContent(w, r, "index.html", info.ModTime(), strings.NewReader(page))
}

func (h *Handler) isContentHashed(root *os.Root, dir, rel string) bool {
	hashed := h.loadManifestHashed(root, dir)
	return hashed[rel]
}

// hashedVariant returns the one content-hashed file the manifest lists for the
// plain name rel (boot_splash.js -> boot_splash.d93a833d.js), or "" when there
// is none or more than one.
func (h *Handler) hashedVariant(root *os.Root, dir, rel string) string {
	ext := path.Ext(rel)
	prefix := strings.TrimSuffix(rel, ext) + "."
	match := ""
	for name := range h.loadManifestHashed(root, dir) {
		digest, hasPrefix := strings.CutPrefix(name, prefix)
		digest, hasExt := strings.CutSuffix(digest, ext)
		if !hasPrefix || !hasExt || len(digest) != 8 {
			continue
		}
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}
		if match != "" {
			return ""
		}
		match = name
	}
	return match
}

// loadManifestHashed reads precache_manifest.json emitted by
// `flutter build web --web-content-hash` and returns the set of relative paths
// with urlHashed: true. Results are cached per (dir, modTime, size).
func (h *Handler) loadManifestHashed(root *os.Root, dir string) map[string]bool {
	f, info, ok := openRegular(root, "precache_manifest.json")
	if !ok {
		return nil
	}
	defer f.Close()

	h.mu.RLock()
	if h.manifest.dir == dir && h.manifest.modTime.Equal(info.ModTime()) && h.manifest.size == info.Size() {
		cached := h.manifest.hashed
		h.mu.RUnlock()
		return cached
	}
	h.mu.RUnlock()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil
	}
	parsed := parsePrecacheManifest(data)

	h.mu.Lock()
	h.manifest = manifestCache{
		dir:     dir,
		modTime: info.ModTime(),
		size:    info.Size(),
		hashed:  parsed,
	}
	h.mu.Unlock()
	return parsed
}

// parsePrecacheManifest parses Flutter's precache_manifest.json. It supports
// both the top-level JSON array format `[{"url":"...","urlHashed":true}]` and
// an object wrapper `{"entries":[...]}` or `{"assets":[...]}`.
func parsePrecacheManifest(data []byte) map[string]bool {
	type entry struct {
		URL       string `json:"url"`
		URLHashed bool   `json:"urlHashed"`
	}
	var entries []entry
	if err := json.Unmarshal(data, &entries); err != nil {
		var wrapper struct {
			Entries []entry `json:"entries"`
			Assets  []entry `json:"assets"`
		}
		if err2 := json.Unmarshal(data, &wrapper); err2 != nil {
			return nil
		}
		if len(wrapper.Entries) > 0 {
			entries = wrapper.Entries
		} else {
			entries = wrapper.Assets
		}
	}
	out := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !e.URLHashed || e.URL == "" {
			continue
		}
		clean := strings.TrimPrefix(path.Clean("/"+e.URL), "/")
		if clean != "" && clean != "." {
			out[clean] = true
		}
	}
	return out
}

func openPrecompressed(root *os.Root, rel, acceptEncoding string) (string, *os.File, fs.FileInfo, bool) {
	if acceptEncoding == "" {
		return "", nil, nil, false
	}
	if acceptsEncoding(acceptEncoding, "br") {
		if f, info, ok := openRegular(root, rel+".br"); ok {
			return "br", f, info, true
		}
	}
	if acceptsEncoding(acceptEncoding, "gzip") {
		if f, info, ok := openRegular(root, rel+".gz"); ok {
			return "gzip", f, info, true
		}
	}
	return "", nil, nil, false
}

func acceptsEncoding(header, target string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), target) {
			continue
		}
		// Reject explicit q=0.
		rejected := false
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				v = strings.TrimSpace(v)
				if v == "0" || v == "0.0" || v == "0.00" || v == "0.000" {
					rejected = true
				}
			}
		}
		if !rejected {
			return true
		}
	}
	return false
}

func contentTypeFor(rel string) string {
	ext := strings.ToLower(path.Ext(rel))
	if ct, ok := explicitMIME[ext]; ok {
		return ct
	}
	return mime.TypeByExtension(ext)
}

func isHiddenPath(rel string) bool {
	return strings.HasPrefix(rel, ".") || strings.Contains(rel, "/.") || strings.Contains(rel, `\`)
}

func openRegular(root *os.Root, rel string) (*os.File, fs.FileInfo, bool) {
	if rel == "" || rel == "." || !fs.ValidPath(rel) {
		return nil, nil, false
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, false
	}
	return f, info, true
}
