// Package health provides the standard NeoLabs liveness, readiness, and version
// HTTP endpoints so every app exposes identical probes:
//   - GET /health/live   (and /health alias): 200 {"status":"ok",...}
//   - GET /health/ready  (and /ready alias):  200 or 503 with per-check results
//   - GET /api/version:                       200 {"version":"..."}
package health

import (
	"context"
	"net/http"

	"github.com/NeoLabs-Systems/neolabs-go/httpx"
)

// Check verifies one dependency required for readiness. Returning a non-nil
// error marks the dependency unhealthy and causes /health/ready to return 503.
type Check func(ctx context.Context) error

// Options configures the standard health probe handlers.
type Options struct {
	// Version is the build version reported by /health/live and /api/version.
	Version string
	// Process names the process role (defaults to "http").
	Process string
	// Checks maps dependency names (e.g. "database", "storage") to probes.
	Checks map[string]Check
}

// Register mounts /health/live, /health, /health/ready, /ready, and
// /api/version onto mux.
func Register(mux *http.ServeMux, opts Options) {
	process := opts.Process
	if process == "" {
		process = "http"
	}

	live := func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"status":  "ok",
			"process": process,
		}
		if opts.Version != "" {
			resp["version"] = opts.Version
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	}

	ready := func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		results := make(map[string]string, len(opts.Checks))
		healthy := true
		for name, fn := range opts.Checks {
			if fn == nil {
				results[name] = "ok"
				continue
			}
			if err := fn(ctx); err != nil {
				healthy = false
				results[name] = "failed"
			} else {
				results[name] = "ok"
			}
		}
		status := http.StatusOK
		state := "ready"
		if !healthy {
			status = http.StatusServiceUnavailable
			state = "not_ready"
		}
		resp := map[string]any{
			"status": state,
			"checks": results,
		}
		if opts.Version != "" {
			resp["version"] = opts.Version
		}
		httpx.WriteJSON(w, status, resp)
	}

	version := func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{
			"version": opts.Version,
		})
	}

	mux.HandleFunc("GET /health/live", live)
	mux.HandleFunc("GET /health", live)
	mux.HandleFunc("GET /health/ready", ready)
	mux.HandleFunc("GET /ready", ready)
	mux.HandleFunc("GET /api/version", version)
}
