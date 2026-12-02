package httpx

import (
	"log/slog"
	"net/http"
	"time"
)

// Standard HTTP server defaults shared across all NeoLabs Go servers.
const (
	DefaultReadHeaderTimeout = 30 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
	DefaultMaxHeaderBytes    = 1 << 20 // 1 MiB
)

// NewServer constructs an *http.Server with NeoLabs' standard timeouts, header
// cap, and slog-backed ErrorLog so net/http never falls back to stdlib log.
func NewServer(addr string, handler http.Handler, log *slog.Logger) *http.Server {
	if log == nil {
		log = slog.Default()
	}
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: DefaultReadHeaderTimeout,
		IdleTimeout:       DefaultIdleTimeout,
		MaxHeaderBytes:    DefaultMaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}
