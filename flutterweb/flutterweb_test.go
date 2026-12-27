package flutterweb

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupWebDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("index.html", `<!doctype html><html><head><base href="/"></head><body>app</body></html>`)
	mustWrite("flutter_bootstrap.js", `console.log("boot");`)
	mustWrite("version.json", `{"version":"1.0.0"}`)
	mustWrite("main.dart.abc123.wasm", "raw-wasm-bytes")
	mustWrite("main.dart.abc123.wasm.br", "br-wasm-bytes")
	mustWrite("main.dart.abc123.wasm.gz", "gz-wasm-bytes")
	mustWrite("main.dart.abc123.mjs", "export default 1;")
	mustWrite("canvaskit/skwasm.wasm", "skwasm-bytes")
	mustWrite(".secret", "hidden")
	mustWrite("precache_manifest.json", `[
		{"url":"main.dart.abc123.wasm","urlHashed":true},
		{"url":"main.dart.abc123.mjs","urlHashed":true},
		{"url":"canvaskit/skwasm.wasm","urlHashed":false}
	]`)
	return dir
}

func TestCachingAndMIMEMatrix(t *testing.T) {
	dir := setupWebDir(t)
	h := New(Options{
		Dir:                  func() string { return dir },
		CrossOriginIsolation: IsolationCredentialless,
		InjectHead:           func(*http.Request) string { return `<script src="/t.js"></script>` },
	})

	t.Run("redirect bare prefix", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app?x=1", nil))
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/app/?x=1" {
			t.Fatalf("got %d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("index rewrite, inject, no-cache, isolation", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("Cache-Control=%q", cc)
		}
		if rec.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" ||
			rec.Header().Get("Cross-Origin-Embedder-Policy") != "credentialless" {
			t.Fatalf("isolation headers missing: %v", rec.Header())
		}
		body := rec.Body.String()
		if !strings.Contains(body, `<base href="/app/">`) || !strings.Contains(body, `<script src="/t.js"></script></head>`) {
			t.Fatalf("unexpected body: %s", body)
		}
	})

	t.Run("hashed wasm gets immutable, br sidecar, wasm MIME", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/app/main.dart.abc123.wasm", nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d", rec.Code)
		}
		if rec.Header().Get("Content-Type") != "application/wasm" {
			t.Fatalf("Content-Type=%q", rec.Header().Get("Content-Type"))
		}
		if rec.Header().Get("Content-Encoding") != "br" {
			t.Fatalf("Content-Encoding=%q", rec.Header().Get("Content-Encoding"))
		}
		if rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("Cache-Control=%q", rec.Header().Get("Cache-Control"))
		}
		if rec.Body.String() != "br-wasm-bytes" {
			t.Fatalf("body=%q", rec.Body.String())
		}
	})

	t.Run("gzip fallback when br excluded", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/app/main.dart.abc123.wasm", nil)
		req.Header.Set("Accept-Encoding", "gzip, br;q=0")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "gzip" || rec.Body.String() != "gz-wasm-bytes" {
			t.Fatalf("enc=%q body=%q", rec.Header().Get("Content-Encoding"), rec.Body.String())
		}
	})

	t.Run("unhashed canvaskit stays no-cache", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/canvaskit/skwasm.wasm", nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("code=%d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
		}
	})

	t.Run("bootstrap always revalidates", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/flutter_bootstrap.js", nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("code=%d cc=%q", rec.Code, rec.Header().Get("Cache-Control"))
		}
	})

	t.Run("SPA fallback vs missing asset vs hidden file", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/settings/keys", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<base href="/app/">`) {
			t.Fatalf("SPA fallback failed: %d", rec.Code)
		}

		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/missing.wasm", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing asset got %d", rec.Code)
		}

		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/.secret", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("hidden file got %d", rec.Code)
		}

		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/app/../etc/passwd", nil))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusOK {
			t.Fatalf("traversal unexpected code %d", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "root:") {
			t.Fatal("path traversal leaked file")
		}
	})
}

func TestIsolationOffAndRequireCorp(t *testing.T) {
	dir := setupWebDir(t)

	off := New(Options{Dir: func() string { return dir }})
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest("GET", "/app/", nil))
	if rec.Header().Get("Cross-Origin-Opener-Policy") != "" || rec.Header().Get("Cross-Origin-Embedder-Policy") != "" {
		t.Fatalf("expected no isolation headers when off: %v", rec.Header())
	}

	rc := New(Options{Dir: func() string { return dir }, CrossOriginIsolation: IsolationRequireCorp})
	rec = httptest.NewRecorder()
	rc.ServeHTTP(rec, httptest.NewRequest("GET", "/app/", nil))
	if rec.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" ||
		rec.Header().Get("Cross-Origin-Embedder-Policy") != "require-corp" {
		t.Fatalf("expected require-corp headers: %v", rec.Header())
	}
}

func TestPlainNameServesHashedFile(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"splash.0a1b2c3d.js": "splash",
		"twice.11111111.js":  "old",
		"twice.22222222.js":  "new",
		"precache_manifest.json": `[
			{"url":"splash.0a1b2c3d.js","urlHashed":true},
			{"url":"twice.11111111.js","urlHashed":true},
			{"url":"twice.22222222.js","urlHashed":true}
		]`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := New(Options{Dir: func() string { return dir }})
	get := func(url string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		return rec
	}

	rec := get("/app/splash.js")
	if rec.Code != http.StatusOK || rec.Body.String() != "splash" {
		t.Fatalf("plain name: %d %q", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("plain name Cache-Control=%q", cc)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("plain name Content-Type=%q", ct)
	}
	// Unknown, ambiguous and outdated hashed names stay missing.
	for _, url := range []string{"/app/other.js", "/app/twice.js", "/app/splash.ffffffff.js", "/app/splash.css"} {
		if code := get(url).Code; code != http.StatusNotFound {
			t.Fatalf("%s: got %d", url, code)
		}
	}
}
