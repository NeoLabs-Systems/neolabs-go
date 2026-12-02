package webclient

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebClientSPAAndLanding(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "app")
	landingDir := filepath.Join(dir, "landing")
	_ = os.MkdirAll(appDir, 0o755)
	_ = os.MkdirAll(landingDir, 0o755)
	_ = os.WriteFile(filepath.Join(appDir, "index.html"), []byte("<html><head></head><body>APP</body></html>"), 0o644)
	_ = os.WriteFile(filepath.Join(appDir, "main.dart.js"), []byte("console.log(1)"), 0o644)
	_ = os.WriteFile(filepath.Join(landingDir, "index.html"), []byte("<html><head></head><body>LANDING</body></html>"), 0o644)

	h, err := New(Options{
		AppDir:     appDir,
		LandingDir: landingDir,
		SignedIn:   func(r *http.Request) bool { return r.Header.Get("X-Signed-In") == "1" },
		InjectAppHead: func(*http.Request) string {
			return `<script src="/_neolabs/telemetry.js"></script>`
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer h.Close()

	// Signed-in visitor at "/" redirects to /app/?from=landing.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Signed-In", "1")
	rec := httptest.NewRecorder()
	h.ServeLanding(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/app/?from=landing" {
		t.Fatalf("signed-in landing: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// SPA route falls back to index.html with injected head snippet and no-store.
	rec = httptest.NewRecorder()
	h.ServeApp(rec, httptest.NewRequest(http.MethodGet, "/app/settings/account", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "telemetry.js") {
		t.Fatalf("SPA fallback failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected no-store on index.html, got %q", rec.Header().Get("Cache-Control"))
	}

	// Missing asset with extension returns 404.
	rec = httptest.NewRecorder()
	h.ServeApp(rec, httptest.NewRequest(http.MethodGet, "/app/missing.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset code = %d, want 404", rec.Code)
	}
}
