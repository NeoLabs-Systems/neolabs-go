package health

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	failing := false
	Register(mux, Options{
		Version: "1.2.3",
		Checks: map[string]Check{
			"database": func(context.Context) error {
				if failing {
					return errors.New("db down")
				}
				return nil
			},
		},
	})

	for _, p := range []string{"/health/live", "/health", "/health/ready", "/ready", "/api/version"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", p, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "1.2.3") {
			t.Fatalf("%s body missing version: %s", p, rec.Body.String())
		}
	}

	failing = true
	for _, p := range []string{"/health/ready", "/ready"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("degraded %s status = %d, want 503", p, rec.Code)
		}
	}
}
