package httpx

import (
	"context"
	"net/http"
	"sync/atomic"
)

// DrainOptions customises which requests Drain rejects or cancels during
// graceful shutdown.
type DrainOptions struct {
	// ShouldReject reports whether a new request should be turned away with 503
	// once Drain.Start has been called (e.g. long-running uploads).
	ShouldReject func(*http.Request) bool
	// IsStream reports whether a request is a long-lived stream (SSE, WS) whose
	// context should be cancelled when Drain.Start runs.
	IsStream func(*http.Request) bool
}

// Drain coordinates graceful HTTP shutdown: in-flight requests finish while
// configured write/upload requests receive 503 and long-lived streams end.
type Drain struct {
	opts     DrainOptions
	draining atomic.Bool
	ctx      context.Context
	cancel   context.CancelFunc
}

// NewDrain returns an active Drain. Pass Server.RegisterOnShutdown(d.Start).
func NewDrain(opts DrainOptions) *Drain {
	ctx, cancel := context.WithCancel(context.Background())
	return &Drain{opts: opts, ctx: ctx, cancel: cancel}
}

// Start marks the server as draining and cancels tracked stream contexts.
func (d *Drain) Start() {
	d.draining.Store(true)
	d.cancel()
}

// Draining reports whether Start has been called.
func (d *Drain) Draining() bool { return d.draining.Load() }

// Middleware returns the HTTP middleware enforcing the drain.
func (d *Drain) Middleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if d.draining.Load() {
				w.Header().Set("Connection", "close")
				if d.opts.ShouldReject != nil && d.opts.ShouldReject(r) {
					w.Header().Set("Retry-After", "30")
					WriteErrorStatus(w, r, http.StatusServiceUnavailable, "SERVER_STOPPING", "The server is restarting. Try again in a moment.")
					return
				}
			}
			if d.opts.IsStream != nil && d.opts.IsStream(r) {
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				stop := context.AfterFunc(d.ctx, cancel)
				defer stop()
				r = r.WithContext(ctx)
			}
			next.ServeHTTP(w, r)
		})
	}
}
